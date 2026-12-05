package evidenceformat

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"io"
)

var le = binary.LittleEndian
var fileMagic = []byte{'F', 'E', 'V', 13, 10, 26, 10, 0}
var endMagic = []byte{'F', 'E', 'V', 'E', 'N', 'D', 0, 1}

func headerBytes(h Header) []byte {
	b := make([]byte, HeaderSize)
	copy(b, fileMagic)
	le.PutUint16(b[8:], 1)
	le.PutUint16(b[10:], h.Minor)
	le.PutUint32(b[12:], HeaderSize)
	le.PutUint16(b[16:], 1)
	le.PutUint16(b[20:], 1)
	le.PutUint16(b[22:], 1)
	copy(b[32:], h.LogicalID[:])
	s := sha256.Sum256(b[:64])
	copy(b[64:], s[:])
	return b
}
func parseHeader(b []byte) (Header, error) {
	var h Header
	if len(b) != HeaderSize || !bytes.Equal(b[:8], fileMagic) {
		return h, Corrupt
	}
	if le.Uint16(b[8:]) != 1 || le.Uint16(b[16:]) != 1 {
		return h, UnsupportedVersion
	}
	if le.Uint16(b[20:]) != 1 || le.Uint16(b[22:]) != 1 {
		return h, UnsupportedCodec
	}
	if le.Uint32(b[12:]) != HeaderSize || le.Uint64(b[24:]) != 0 {
		return h, UnsupportedFeature
	}
	s := sha256.Sum256(b[:64])
	if !bytes.Equal(s[:], b[64:]) {
		return h, Corrupt
	}
	copy(h.LogicalID[:], b[32:64])
	h.Minor = le.Uint16(b[10:])
	return h, nil
}

type frame struct {
	typ            uint16
	ordinal, first uint64
	count          uint32
	c, u           uint64
	digest         Digest
}

func frameBytes(f frame) []byte {
	b := make([]byte, FrameSize)
	copy(b, "FBLK")
	le.PutUint16(b[4:], f.typ)
	le.PutUint64(b[8:], f.ordinal)
	le.PutUint64(b[16:], f.first)
	le.PutUint32(b[24:], f.count)
	le.PutUint64(b[32:], f.c)
	le.PutUint64(b[40:], f.u)
	copy(b[48:], f.digest[:])
	s := sha256.Sum256(b[:80])
	copy(b[80:], s[:16])
	return b
}
func parseFrame(b []byte) (frame, error) {
	var f frame
	if len(b) != FrameSize || string(b[:4]) != "FBLK" {
		return f, Corrupt
	}
	if le.Uint16(b[6:]) != 0 || le.Uint32(b[28:]) != 0 {
		return f, UnsupportedFeature
	}
	s := sha256.Sum256(b[:80])
	if !bytes.Equal(s[:16], b[80:]) {
		return f, Corrupt
	}
	f = frame{typ: le.Uint16(b[4:]), ordinal: le.Uint64(b[8:]), first: le.Uint64(b[16:]), count: le.Uint32(b[24:]), c: le.Uint64(b[32:]), u: le.Uint64(b[40:])}
	copy(f.digest[:], b[48:80])
	switch f.typ {
	case 1:
		if f.count == 0 || f.count > MaxRecords || f.c == 0 || f.c > MaxStored || f.u > MaxDecoded {
			return f, LimitExceeded
		}
	case 2:
		if f.c == 0 || f.c > MaxPage || f.c != f.u || f.first != 0 || f.count > 16384 {
			return f, LimitExceeded
		}
	default:
		return f, UnsupportedFeature
	}
	return f, nil
}

type footer struct {
	size, start, length, frames, records, pages uint64
	prefix, index, root                         Digest
}

func footerBytes(f footer) []byte {
	b := make([]byte, FooterSize)
	copy(b, endMagic)
	le.PutUint16(b[8:], 1)
	le.PutUint32(b[12:], FooterSize)
	for i, n := range []uint64{f.size, f.start, f.length, f.frames, f.records, f.pages} {
		le.PutUint64(b[16+i*8:], n)
	}
	copy(b[64:], f.prefix[:])
	copy(b[96:], f.index[:])
	copy(b[128:], f.root[:])
	s := sha256.Sum256(b[:160])
	copy(b[160:], s[:])
	return b
}
func parseFooter(b []byte, size uint64) (footer, error) {
	var f footer
	if len(b) != FooterSize || !bytes.Equal(b[:8], endMagic) {
		return f, Unfinalized
	}
	if le.Uint16(b[8:]) != 1 {
		return f, UnsupportedVersion
	}
	if le.Uint32(b[12:]) != FooterSize {
		return f, Corrupt
	}
	s := sha256.Sum256(b[:160])
	if !bytes.Equal(s[:], b[160:]) {
		return f, Corrupt
	}
	f = footer{size: le.Uint64(b[16:]), start: le.Uint64(b[24:]), length: le.Uint64(b[32:]), frames: le.Uint64(b[40:]), records: le.Uint64(b[48:]), pages: le.Uint64(b[56:])}
	copy(f.prefix[:], b[64:96])
	copy(f.index[:], b[96:128])
	copy(f.root[:], b[128:160])
	end, e := add(f.start, f.length)
	if e != nil || size < HeaderSize+FooterSize || size > MaxFile || f.size != size || f.start < HeaderSize || end != size-FooterSize || f.length > MaxIndex || f.pages == 0 {
		return f, Corrupt
	}
	return f, nil
}
func readFull(r io.Reader, b []byte) error {
	_, e := io.ReadFull(r, b)
	if e == io.EOF || e == io.ErrUnexpectedEOF {
		return Truncated
	}
	return e
}
