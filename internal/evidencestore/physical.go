package evidencestore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"io"
	"os"

	f "github.com/mohammadali-al/fleet-control-monitoring-platform/internal/evidenceformat"
)

type scratch struct{ *os.File }

func (s *scratch) Close() error { p := s.Name(); e := s.File.Close(); _ = os.Remove(p); return e }
func Scratch(dir string) f.ScratchFactory {
	return func() (f.Scratch, error) {
		h, e := os.CreateTemp(dir, ".index-*.tmp")
		if e != nil {
			return nil, e
		}
		return &scratch{h}, nil
	}
}

// InspectSegment binds every physical frame and footer hash without entering a
// compressed body decoder. MetadataReader itself denies packet-range reads.
func InspectSegment(ctx context.Context, h *os.File, o Object, machine, scratchDir string) (*f.MetadataReader, error) {
	m, e := f.OpenMetadata(ctx, h, int64(o.Bytes), f.Limits{}, Scratch(scratchDir))
	if e != nil {
		return nil, e
	}
	if Hex(m.Header.LogicalID) != o.ID {
		return nil, f.Corrupt
	}
	name, e := field[string](m.Root, 2)
	if e != nil || name != machine {
		return nil, f.Corrupt
	}
	foot := make([]byte, f.FooterSize)
	if _, e = h.ReadAt(foot, int64(o.Bytes)-f.FooterSize); e != nil {
		return nil, e
	}
	le := binary.LittleEndian
	start := le.Uint64(foot[24:])
	head := make([]byte, f.HeaderSize)
	if _, e = h.ReadAt(head, 0); e != nil {
		return nil, e
	}
	prefix := sha256.New()
	prefix.Write(head)
	off := uint64(f.HeaderSize)
	it, e := m.Iterate(ctx, 1)
	if e != nil {
		return nil, e
	}
	for {
		r, e := it.Next()
		if e == io.EOF {
			break
		}
		if e != nil {
			return nil, e
		}
		if e = ctx.Err(); e != nil {
			return nil, e
		}
		fh := make([]byte, f.FrameSize)
		if _, e = h.ReadAt(fh, int64(off)); e != nil {
			return nil, e
		}
		d := sha256.Sum256(fh[:80])
		if string(fh[:4]) != "FBLK" || le.Uint16(fh[4:]) != 1 || le.Uint16(fh[6:]) != 0 || le.Uint32(fh[28:]) != 0 || !bytes.Equal(d[:16], fh[80:]) {
			return nil, f.Corrupt
		}
		for key, val := range map[uint32]uint64{1: le.Uint64(fh[8:]), 2: off, 3: f.FrameSize + le.Uint64(fh[32:]), 4: le.Uint64(fh[16:]), 5: uint64(le.Uint32(fh[24:])), 6: le.Uint64(fh[40:]), 7: le.Uint64(fh[32:])} {
			v, e := field[uint64](r, key)
			if e != nil || v != val {
				return nil, f.Corrupt
			}
		}
		want, e := field[[]byte](r, 8)
		if e != nil || !bytes.Equal(want, fh[48:80]) {
			return nil, f.Corrupt
		}
		n := le.Uint64(fh[32:])
		if off > start || start-off < f.FrameSize || n > start-off-f.FrameSize {
			return nil, f.Corrupt
		}
		prefix.Write(fh)
		sum := sha256.New()
		if _, e = io.Copy(io.MultiWriter(sum, prefix), io.NewSectionReader(h, int64(off+f.FrameSize), int64(n))); e != nil {
			return nil, e
		}
		if !bytes.Equal(sum.Sum(nil), want) {
			return nil, f.Corrupt
		}
		off += f.FrameSize + n
	}
	if off != start || !bytes.Equal(prefix.Sum(nil), foot[64:96]) {
		return nil, f.Corrupt
	}
	return m, nil
}
func Verify(ctx context.Context, p string, o Object, machine string) error {
	if e := o.Validate(); e != nil {
		return e
	}
	h, e := OpenRegular(p)
	if e != nil {
		return e
	}
	defer h.Close()
	sum, e := Hash(ctx, h, o.Bytes)
	if e != nil {
		return e
	}
	if sum != o.SHA256 {
		return f.Corrupt
	}
	if o.Kind == 1 {
		if o.Format == 1 {
			return nil
		}
		_, e = InspectSegment(ctx, h, o, machine, filepathDir(p))
		return e
	}
	if _, e = h.Seek(0, 0); e != nil {
		return e
	}
	d, e := ReadDocument(ctx, io.NewSectionReader(h, 0, int64(o.Bytes)), o.Kind == 2)
	if e != nil {
		return e
	}
	d.Bytes = o.Bytes
	if Hex(d.Digest) != o.SHA256 {
		return f.Corrupt
	}
	if e = d.Bind(machine); e != nil {
		return e
	}
	if o.Kind == 2 {
		got, e := SessionObject(d)
		if e != nil {
			return e
		}
		if got != o {
			return f.Corrupt
		}
	} else if o.ID != Hex(f.MachineID(machine)) {
		return f.Corrupt
	}
	return nil
}
func filepathDir(p string) string {
	for i := len(p) - 1; i >= 0; i-- {
		if os.IsPathSeparator(p[i]) {
			return p[:i]
		}
	}
	return "."
}
func rootHash(refs []string) (string, error) {
	h := sha256.New()
	for _, s := range refs {
		b, e := hex.DecodeString(s)
		if e != nil || len(b) != 32 {
			return "", f.Corrupt
		}
		h.Write([]byte(hex.EncodeToString(b)))
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func bindEntry(h *os.File, o Object, row f.Fields, m *f.MetadataReader) error {
	head := make([]byte, f.HeaderSize)
	if _, e := h.ReadAt(head, 0); e != nil {
		return e
	}
	le := binary.LittleEndian
	if _, ok := row[10]; ok {
		v, e := field[uint64](row, 10)
		if e != nil || v != 2 {
			return f.Corrupt
		}
	}
	for key, want := range map[uint32][]uint64{14: {uint64(le.Uint16(head[8:])), uint64(le.Uint16(head[10:]))}, 15: {uint64(le.Uint16(head[16:])), uint64(le.Uint16(head[18:]))}} {
		if _, ok := row[key]; ok {
			v, e := field[[]uint64](row, key)
			if e != nil || len(v) != 2 || v[0] != want[0] || v[1] != want[1] {
				return f.Corrupt
			}
		}
	}
	// Compare supplied known claims only; absent source facts remain unknown.
	for entry, root := range map[uint32]uint32{5: 3, 6: 10, 7: 6, 8: 7, 17: 8, 18: 9, 22: 11} {
		a, ok := row[entry]
		if !ok {
			continue
		}
		if len(a) == 1 && a[0] == 0xf6 {
			continue
		}
		b, ok := m.Root[root]
		if !ok || !bytes.Equal(a, b) {
			return f.Corrupt
		}
	}
	if raw, ok := row[16]; ok {
		want, e := field[[]byte](row, 16)
		if e != nil {
			return e
		}
		foot := make([]byte, f.FooterSize)
		if _, e = h.ReadAt(foot, int64(o.Bytes)-f.FooterSize); e != nil {
			return e
		}
		if !bytes.Equal(want, foot[96:128]) {
			return f.Corrupt
		}
		_ = raw
	}
	if _, ok := row[24]; ok {
		got, e := digest(row, 24)
		if e != nil || got != o.ID {
			return f.Corrupt
		}
	}
	return nil
}
