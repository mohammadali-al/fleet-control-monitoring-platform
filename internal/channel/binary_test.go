package channel

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"github.com/coder/websocket"
	"net/http"
	"testing"
	"time"
)

func transportCount() int {
	n := 0
	transports.Range(func(_, _ any) bool { n++; return true })
	return n
}
func TestFailedHandshakeReleasesTransportState(t *testing.T) {
	h := newHarness(t)
	l, _, stop := h.startListener("127.0.0.1:0")
	defer stop()
	baseline := transportCount()
	for i := 0; i < 8; i++ {
		cfg := h.dialerConfig(l.Addr().String(), h.main, h.ca.CertPEM())
		cfg.MachineID = "wrong-certificate-claim"
		d, e := NewDialer(cfg)
		if e != nil {
			t.Fatal(e)
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		connected, e := d.runOnce(ctx)
		cancel()
		if connected || e == nil {
			t.Fatal("wrong CN accepted")
		}
	}
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) && transportCount() != baseline {
		time.Sleep(time.Millisecond)
	}
	if n := transportCount(); n != baseline {
		t.Fatalf("failed handshakes retained %d connection states", n-baseline)
	}
}
func TestBinaryFrameLimitsAndJSONExclusion(t *testing.T) {
	frame := &BinaryChunk{Kind: 1, Connection: [32]byte{1}, Request: [32]byte{2}, LogicalID: [32]byte{3}, Digest: [32]byte{4}, Offset: 123, EOF: true, Data: make([]byte, BinaryChunkLimit)}
	raw, e := frame.MarshalBinary()
	if e != nil {
		t.Fatal(e)
	}
	back, e := parseBinary(raw)
	if e != nil || len(back.Data) != BinaryChunkLimit || back.Offset != 123 || back.Connection != frame.Connection {
		t.Fatal(back, e)
	}
	for _, edit := range []func([]byte){func(b []byte) { binary.LittleEndian.PutUint16(b[4:], 2) }, func(b []byte) { binary.LittleEndian.PutUint32(b[152:], ^uint32(0)) }, func(b []byte) { binary.LittleEndian.PutUint64(b[144:], ^uint64(0)) }, func(b []byte) { binary.LittleEndian.PutUint32(b[12:], 8) }} {
		b := append([]byte(nil), raw...)
		edit(b)
		if _, e = parseBinary(b); e == nil {
			t.Fatal("invalid frame accepted")
		}
	}
	env := Envelope{Type: TypeEvBinary, Binary: frame, Transport: Transport{Binary: true}}
	p, _ := json.Marshal(env)
	var members map[string]any
	json.Unmarshal(p, &members)
	if len(members) != 1 || members["type"] != TypeEvBinary {
		t.Fatal("binary data leaked into JSON", string(p))
	}
	if (&EvidenceCapabilities{Framing: []uint16{1}}).Supported() {
		t.Fatal("partial axes accepted")
	}
}

func TestEachCapabilityAxisMustNegotiateIndependently(t *testing.T) {
	for _, axis := range []string{"framing", "storage", "container", "record", "metadata", "compression"} {
		t.Run(axis, func(t *testing.T) {
			c := capabilities()
			switch axis {
			case "framing":
				c.Framing = []uint16{2}
			case "storage":
				c.Storage = nil
			case "container":
				c.Container = []uint16{2}
			case "record":
				c.Record = []uint16{2}
			case "metadata":
				c.Metadata = []uint16{2}
			case "compression":
				c.Compression = []uint16{2}
			}
			if c.Supported() {
				t.Fatal("incompatible axis accepted")
			}
		})
	}
	local := capabilities()
	if stateTransport(&transportState{local: local}).Binary {
		t.Fatal("new/old peer invented capabilities")
	}
	if stateTransport(&transportState{remote: local}).Binary {
		t.Fatal("old/new peer invented capabilities")
	}
}

func TestOldPeerJSONControlWorksWithoutBinaryNegotiation(t *testing.T) {
	h := newHarness(t)
	l, _, stop := h.startListener("127.0.0.1:0")
	defer stop()
	cfg := h.dialerConfig(l.Addr().String(), h.main, h.ca.CertPEM())
	tr := &http.Transport{TLSClientConfig: cfg.TLS}
	defer tr.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	c, _, e := websocket.Dial(ctx, "wss://"+l.Addr().String()+Path, &websocket.DialOptions{HTTPClient: &http.Client{Transport: tr}})
	if e != nil {
		t.Fatal(e)
	}
	defer c.CloseNow()
	defer transports.Delete(c)
	raw, _ := json.Marshal(HelloPayload{MachineID: mainID})
	if e = WriteEnvelope(ctx, c, Envelope{Type: TypeHello, ID: "old-hello", Payload: raw}); e != nil {
		t.Fatal(e)
	}
	ack, e := ReadEnvelope(ctx, c)
	if e != nil || ack.Type != TypeHelloAck {
		t.Fatal(ack, e)
	}
	if stateTransport(connectionState(c)).Binary {
		t.Fatal("old peer inferred binary support")
	}
	if e = WriteEnvelope(ctx, c, Envelope{Type: TypePing, ID: "old-ping"}); e != nil {
		t.Fatal(e)
	}
	pong, e := ReadEnvelope(ctx, c)
	if e != nil || pong.Type != TypePong || pong.ID != "old-ping" {
		t.Fatal(pong, e)
	}
	if e = WriteEnvelope(ctx, c, Envelope{Type: TypeEvBinary, Binary: &BinaryChunk{Kind: 1, Data: []byte("raw")}}); e == nil {
		t.Fatal("unnegotiated binary write accepted")
	}
}
