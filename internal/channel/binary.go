package channel

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"sync"

	"github.com/coder/websocket"
)

const BinaryHeaderSize = 160
const BinaryChunkLimit = 256 << 10
const TypeEvInventory = "ev-inventory"
const TypeEvObjectRange = "ev-object-range"
const TypeEvObjectAck = "ev-object-ack"
const TypeEvBinary = "ev-binary"

// EvidenceCapabilities describes independent format axes, never product versions
// or a particular zstd compression level.
type EvidenceCapabilities struct {
	Framing     []uint16 `json:"framing"`
	Storage     []uint16 `json:"storage"`
	Container   []uint16 `json:"container"`
	Record      []uint16 `json:"record"`
	Metadata    []uint16 `json:"metadata"`
	Compression []uint16 `json:"compression"`
	Nonce       string   `json:"nonce"`
}

func capabilities() *EvidenceCapabilities {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return nil
	}
	return &EvidenceCapabilities{[]uint16{1}, []uint16{1}, []uint16{1}, []uint16{1}, []uint16{1}, []uint16{1}, hex.EncodeToString(b)}
}
func (c *EvidenceCapabilities) Supported() bool {
	if c == nil {
		return false
	}
	for _, axis := range [][]uint16{c.Framing, c.Storage, c.Container, c.Record, c.Metadata, c.Compression} {
		found := false
		for _, v := range axis {
			if v == 1 {
				found = true
			}
		}
		if !found {
			return false
		}
	}
	b, e := hex.DecodeString(c.Nonce)
	return e == nil && len(b) == 32
}

// Transport is authenticated handshake state attached locally to each received
// envelope. It is never accepted from JSON and is scoped to one WebSocket.
type Transport struct {
	Token  [32]byte
	Binary bool
}
type transportState struct {
	mu            sync.Mutex
	local, remote *EvidenceCapabilities
}

var transports sync.Map // *websocket.Conn -> *transportState; removed by readLoop
func connectionState(c *websocket.Conn) *transportState {
	s, _ := transports.LoadOrStore(c, &transportState{})
	return s.(*transportState)
}
func stateTransport(s *transportState) Transport {
	s.mu.Lock()
	defer s.mu.Unlock()
	var t Transport
	if !s.local.Supported() || !s.remote.Supported() {
		return t
	}
	a, b := s.local.Nonce, s.remote.Nonce
	if b < a {
		a, b = b, a
	}
	t.Token = sha256.Sum256([]byte(a + b))
	t.Binary = true
	return t
}
func noteHandshake(c *websocket.Conn, env Envelope, local bool) {
	if env.Type != TypeHello && env.Type != TypeHelloAck {
		return
	}
	var h HelloPayload
	if json.Unmarshal(env.Payload, &h) != nil {
		return
	}
	s := connectionState(c)
	s.mu.Lock()
	defer s.mu.Unlock()
	if local {
		s.local = h.Evidence
	} else {
		s.remote = h.Evidence
	}
}

type BinaryChunk struct {
	Kind                                   uint16
	Connection, Request, LogicalID, Digest [32]byte
	Offset                                 uint64
	EOF                                    bool
	Error                                  uint32
	Data                                   []byte
}

func (b *BinaryChunk) MarshalBinary() ([]byte, error) {
	if b == nil || b.Kind < 1 || b.Kind > 3 || len(b.Data) > BinaryChunkLimit || b.Offset > 1<<40 || uint64(len(b.Data)) > (1<<40)-b.Offset || b.Error > 4 || b.Error != 0 && (len(b.Data) != 0 || !b.EOF) {
		return nil, errors.New("channel: invalid binary frame")
	}
	p := make([]byte, BinaryHeaderSize+len(b.Data))
	copy(p, "FEVC")
	l := binary.LittleEndian
	l.PutUint16(p[4:], 1)
	l.PutUint16(p[8:], BinaryHeaderSize)
	l.PutUint16(p[10:], b.Kind)
	var flags uint32
	if b.EOF {
		flags |= 1
	}
	if b.Error != 0 {
		flags |= 2
	}
	l.PutUint32(p[12:], flags)
	copy(p[16:], b.Connection[:])
	copy(p[48:], b.Request[:])
	copy(p[80:], b.LogicalID[:])
	copy(p[112:], b.Digest[:])
	l.PutUint64(p[144:], b.Offset)
	l.PutUint32(p[152:], uint32(len(b.Data)))
	l.PutUint32(p[156:], b.Error)
	copy(p[160:], b.Data)
	return p, nil
}
func parseBinary(p []byte) (*BinaryChunk, error) {
	if len(p) < BinaryHeaderSize {
		return nil, io.ErrUnexpectedEOF
	}
	l := binary.LittleEndian
	if string(p[:4]) != "FEVC" || l.Uint16(p[4:]) != 1 || l.Uint16(p[6:]) != 0 || l.Uint16(p[8:]) != BinaryHeaderSize || l.Uint32(p[12:])&^uint32(3) != 0 || uint64(l.Uint32(p[152:])) != uint64(len(p)-BinaryHeaderSize) {
		return nil, errors.New("channel: invalid binary header")
	}
	b := &BinaryChunk{Kind: l.Uint16(p[10:]), Offset: l.Uint64(p[144:]), EOF: l.Uint32(p[12:])&1 != 0, Error: l.Uint32(p[156:]), Data: p[160:]}
	copy(b.Connection[:], p[16:48])
	copy(b.Request[:], p[48:80])
	copy(b.LogicalID[:], p[80:112])
	copy(b.Digest[:], p[112:144])
	if (b.Error != 0) != (l.Uint32(p[12:])&2 != 0) {
		return nil, errors.New("channel: invalid error flags")
	}
	if _, e := b.MarshalBinary(); e != nil {
		return nil, e
	}
	return b, nil
}
func readWire(ctx context.Context, c *websocket.Conn) (Envelope, error) {
	typ, r, e := c.Reader(ctx)
	if e != nil {
		return Envelope{}, e
	}
	limit := int64(maxMessageBytes)
	if typ == websocket.MessageBinary {
		limit = BinaryHeaderSize + BinaryChunkLimit
	}
	p, e := io.ReadAll(io.LimitReader(r, limit+1))
	if e != nil {
		return Envelope{}, e
	}
	if int64(len(p)) > limit {
		return Envelope{}, errors.New("channel: message limit exceeded")
	}
	t := stateTransport(connectionState(c))
	if typ == websocket.MessageBinary {
		if !t.Binary {
			return Envelope{}, errors.New("channel: unnegotiated binary frame")
		}
		b, e := parseBinary(p)
		if e != nil {
			return Envelope{}, e
		}
		if b.Connection != t.Token {
			return Envelope{}, errors.New("channel: stale binary connection")
		}
		return Envelope{Type: TypeEvBinary, ID: hex.EncodeToString(b.Request[:]), Binary: b, Transport: t}, nil
	}
	var env Envelope
	if e = json.Unmarshal(p, &env); e != nil {
		return Envelope{}, e
	}
	if env.Type == "" {
		return Envelope{}, errors.New("channel: envelope has no type")
	}
	env.Transport = t
	noteHandshake(c, env, false)
	return env, nil
}
