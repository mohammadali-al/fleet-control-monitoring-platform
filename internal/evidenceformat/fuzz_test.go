package evidenceformat

import (
	"bytes"
	"context"
	"io"
	"os"
	"testing"
)

// memScratch is a bounded test stand-in for caller-owned binary temporary files.
type memScratch struct {
	data   []byte
	pos    int64
	closed bool
	max    int
}

func (m *memScratch) Read(b []byte) (int, error) {
	if m.closed {
		return 0, io.ErrClosedPipe
	}
	if m.pos >= int64(len(m.data)) {
		return 0, io.EOF
	}
	n := copy(b, m.data[m.pos:])
	m.pos += int64(n)
	return n, nil
}
func (m *memScratch) Write(b []byte) (int, error) {
	if m.closed {
		return 0, io.ErrClosedPipe
	}
	if m.pos < 0 || m.pos > int64(m.max) || len(b) > m.max-int(m.pos) {
		return 0, LimitExceeded
	}
	end := int(m.pos) + len(b)
	if end > len(m.data) {
		m.data = append(m.data, make([]byte, end-len(m.data))...)
	}
	copy(m.data[int(m.pos):], b)
	m.pos = int64(end)
	return len(b), nil
}
func (m *memScratch) Seek(off int64, whence int) (int64, error) {
	var base int64
	switch whence {
	case io.SeekStart:
	case io.SeekCurrent:
		base = m.pos
	case io.SeekEnd:
		base = int64(len(m.data))
	default:
		return 0, Corrupt
	}
	if off < -base || off > int64(m.max)-base {
		return 0, LimitExceeded
	}
	m.pos = base + off
	return m.pos, nil
}
func (m *memScratch) Close() error    { m.closed = true; m.data = nil; return nil }
func memoryFactory() (Scratch, error) { return &memScratch{max: 16 << 20}, nil }
func FuzzCBOR(f *testing.F) {
	f.Add([]byte{0xa1, 0x01, 0x00})
	f.Add([]byte{0x9b, 255, 255, 255, 255, 255, 255, 255, 255})
	f.Add([]byte{0xa1, 0x18, 0xff, 0x00})
	f.Fuzz(func(t *testing.T, b []byte) {
		if len(b) > 64<<10 {
			return
		}
		v, e := DecodeFields(b)
		if e == nil {
			_ = ValidateRecord(Record{Fields: v}, true)
			out, e := EncodeFields(v)
			if e != nil || !bytes.Equal(out, b) {
				t.Fatalf("deterministic raw map changed: %v", e)
			}
		}
	})
}
func FuzzZstd(f *testing.F) {
	z, e := newEncoder()
	if e != nil {
		f.Fatal(e)
	}
	b := z.EncodeAll([]byte("seed"), nil)
	_ = z.Close()
	f.Add(b, uint32(4))
	f.Add(ghsaFrame(), uint32(0))
	f.Fuzz(func(t *testing.T, b []byte, n uint32) {
		if len(b) > MaxStored {
			return
		}
		out, e := decodeBlock(b, uint64(n))
		if e == nil && len(out) != int(n) {
			t.Fatal("length escaped")
		}
	})
}
func FuzzContainer(f *testing.F) {
	b, e := os.ReadFile("testdata/all-fields.fev")
	if e != nil {
		f.Fatal(e)
	}
	f.Add(b)
	f.Add([]byte("FEV"))
	f.Fuzz(func(t *testing.T, b []byte) {
		if len(b) > 2<<20 {
			return
		}
		l := Limits{FileBytes: 16 << 20, IndexBytes: 1 << 20, WorkBytes: 16 << 20, ScratchBytes: 8 << 20, Rows: 10000, SortMemory: MaxRow * 2}
		p, e := NewPacketReader(context.Background(), bytes.NewReader(b), l, memoryFactory)
		if e == nil {
			defer p.Close()
			_, _ = p.Finish()
		}
		_, _ = OpenMetadata(context.Background(), bytes.NewReader(b), int64(len(b)), l, memoryFactory)
	})
}
func FuzzDocument(f *testing.F) {
	b, e := os.ReadFile("testdata/zero-session.cbor")
	if e != nil {
		f.Fatal(e)
	}
	f.Add(b)
	f.Fuzz(func(t *testing.T, b []byte) {
		if len(b) > 2<<20 {
			return
		}
		r, e := ReadSession(context.Background(), bytes.NewReader(b), Limits{FileBytes: 2 << 20, WorkBytes: 2 << 20, Rows: 10000})
		if e == nil {
			_ = r.Finish()
		}
	})
}
