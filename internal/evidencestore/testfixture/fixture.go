// Package testfixture builds synthetic evidence without runtime capture.
package testfixture

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"

	f "github.com/mohammadali-al/fleet-control-monitoring-platform/internal/evidenceformat"
	st "github.com/mohammadali-al/fleet-control-monitoring-platform/internal/evidencestore"
)

func Fields(t testing.TB, m map[uint32]any) f.Fields {
	t.Helper()
	v, e := f.NewFields(m)
	if e != nil {
		t.Fatal(e)
	}
	return v
}
func Write(t testing.TB, dir string, d *st.Document) {
	t.Helper()
	name := st.ManifestName
	if d.Kind == 3 {
		id, _ := f.Get[string](d.Identity, 2)
		name = f.SessionFilename(id.Value)
	}
	e := st.Atomic(context.Background(), filepath.Join(dir, name), func(w io.Writer) error { _, e := d.Write(context.Background(), w); return e })
	if e != nil {
		t.Fatal(e)
	}
}
func Session(t testing.TB, dir, machine, id string, gen uint64, final bool, objects []st.Object) *st.Document {
	t.Helper()
	var hashes []f.Digest
	var records uint64
	rows := []f.Fields{}
	for i, o := range objects {
		d, e := f.ParseDigest(o.SHA256)
		if e != nil {
			t.Fatal(e)
		}
		hashes = append(hashes, d)
		rows = append(rows, Fields(t, map[uint32]any{1: uint64(i), 2: d}))
		records++
	}
	i := 0
	root, e := f.SessionRoot(context.Background(), func() (f.Digest, error) {
		if i == len(hashes) {
			return f.Digest{}, io.EOF
		}
		d := hashes[i]
		i++
		return d, nil
	})
	if e != nil {
		t.Fatal(e)
	}
	var first any
	if len(rows) > 0 {
		first = uint64(1)
	}
	identity := Fields(t, map[uint32]any{1: uint64(1), 2: id, 7: "synthetic command", 15: records, 16: uint64(0), 17: map[uint32]any{1: uint64(len(hashes)), 2: first}, 18: root, 21: []uint64{1, 0}, 22: uint64(1), 23: f.SessionID(f.MachineID(machine), id), 24: gen, 25: uint64(1), st.NativeSessionState: map[uint32]any{1: gen, 2: final}, 2048: "unknown optional identity"})
	p := Fields(t, map[uint32]any{1: uint64(1), 2: uint64(0), 3: []f.Fields{identity}, 2048: "optional page"})
	doc := &st.Document{Kind: 3, Identity: identity, Pages: []f.Fields{p}}
	if len(rows) > 0 {
		doc.Pages = append(doc.Pages, Fields(t, map[uint32]any{1: uint64(3), 2: uint64(1), 3: rows}))
	}
	Write(t, dir, doc)
	return doc
}
func Segment(t testing.TB, dir, machine, session string, seed int, payload []byte) (st.Object, f.Fields) {
	return SegmentSessions(t, dir, machine, []string{session}, seed, payload)
}
func SegmentSessions(t testing.TB, dir, machine string, sessions []string, seed int, payload []byte) (st.Object, f.Fields) {
	session := ""
	if len(sessions) == 1 {
		session = sessions[0]
	}
	t.Helper()
	if e := os.MkdirAll(dir, 0750); e != nil {
		t.Fatal(e)
	}
	id := sha256.Sum256([]byte(fmt.Sprintf("synthetic:%s:%d", machine, seed)))
	name := fmt.Sprintf("seg-%x.fev", id)
	h, e := os.Create(filepath.Join(dir, name))
	if e != nil {
		t.Fatal(e)
	}
	w, e := f.NewWriter(context.Background(), h, f.Header{LogicalID: id}, f.WriterOptions{}, st.Scratch(dir))
	if e != nil {
		t.Fatal(e)
	}
	sum := sha256.Sum256(payload)
	record := Fields(t, map[uint32]any{1: session, 2: f.Timestamp{Seconds: int64(seed), Nanos: 17}, 3: uint64(1), 4: f.Endpoint("192.0.2.1:1234"), 5: f.Endpoint("198.51.100.2:443"), 6: f.Flags("TCP", "SYN,ACK"), 10: uint64(1), 11: uint64(len(payload)), 12: sum, 13: payload, 14: f.Address("192.0.2.1")})
	for i, id := range sessions {
		r := record.Clone()
		r.Set(1, id)
		r.Set(2, f.Timestamp{Seconds: int64(seed + i), Nanos: 17})
		if e = w.Append(f.Record{Fields: r}); e != nil {
			t.Fatal(e)
		}
	}
	result, e := w.Finalize(f.Metadata{Machine: f.Value[string]{Present: true, Value: machine}, Dropped: f.Value[uint64]{Present: true, Value: 0}, Completeness: 1})
	if e != nil {
		t.Fatal(e)
	}
	h.Close()
	o := st.Object{Kind: 1, Format: 2, ID: st.Hex(id), SHA256: st.Hex(result.SHA256), Bytes: result.Bytes, File: name}
	row := Fields(t, map[uint32]any{1: session, 2: name, 3: result.SHA256, 4: result.Bytes, 5: uint64(len(sessions)), 6: uint64(0), 9: uint64(1), 10: uint64(2), 12: id, 13: uint64(2), 14: []uint64{1, 0}, 15: []uint64{1, 0}, 16: result.IndexSHA256, 22: uint64(1), 24: id, 253: uint64(0), 2048: "preserve raw entry"})
	return o, row
}
func Manifest(t testing.TB, dir, machine string, rows []f.Fields) *st.Document {
	t.Helper()
	var first any
	if len(rows) > 0 {
		first = uint64(1)
	}
	id := Fields(t, map[uint32]any{1: []uint64{1, 0}, 2: uint64(1), 3: machine, 4: uint64(1), 5: f.MachineID(machine), 6: uint64(1), 7: uint64(1), 8: map[uint32]any{1: uint64(len(rows)), 2: first}, 9: map[uint32]any{1: uint64(0), 2: nil}, 2048: "manifest extension"})
	d := &st.Document{Kind: 1, Identity: id, Pages: []f.Fields{Fields(t, map[uint32]any{1: uint64(1), 2: uint64(0), 3: []f.Fields{id}, 2048: "identity page extension"})}}
	for start := 0; start < len(rows); start += 32 {
		end := min(len(rows), start+32)
		d.Pages = append(d.Pages, Fields(t, map[uint32]any{1: uint64(2), 2: uint64(len(d.Pages)), 3: rows[start:end], 2048: "entry page extension"}))
	}
	Write(t, dir, d)
	return d
}

// PoisonPacket leaves all opaque framing, indexes, prefix/footer and physical
// hashes valid, while making the first compressed packet frame undecodable.
func PoisonPacket(t testing.TB, dir string, o st.Object, row f.Fields) (st.Object, f.Fields) {
	t.Helper()
	p := filepath.Join(dir, o.File)
	b, e := os.ReadFile(p)
	if e != nil {
		t.Fatal(e)
	}
	le := binary.LittleEndian
	foot := b[len(b)-f.FooterSize:]
	start := le.Uint64(foot[24:])
	packet := b[f.HeaderSize:]
	packet[f.FrameSize] ^= 0xff
	bodyLen := le.Uint64(packet[32:])
	packetSum := sha256.Sum256(packet[f.FrameSize : f.FrameSize+bodyLen])
	copy(packet[48:80], packetSum[:])
	d := sha256.Sum256(packet[:80])
	copy(packet[80:96], d[:16])
	dirHash := sha256.New()
	var root f.Digest
	for off := int(start); off < len(b)-f.FooterSize; {
		h := b[off : off+f.FrameSize]
		n := int(le.Uint64(h[32:]))
		page, e := f.DecodeFields(b[off+f.FrameSize : off+f.FrameSize+n])
		if e != nil {
			t.Fatal(e)
		}
		kind, _ := f.Get[uint64](page, 1)
		rows, _ := f.Get[[]f.Fields](page, 5)
		if kind.Value == 1 {
			for _, r := range rows.Value {
				ord, _ := f.Get[uint64](r, 1)
				if ord.Value == 0 {
					r.Set(8, packetSum)
				}
			}
		}
		if kind.Value == 6 {
			for _, r := range rows.Value {
				streams, _ := f.Get[[]f.Fields](r, 13)
				for _, stream := range streams.Value {
					k, _ := f.Get[uint64](stream, 1)
					if k.Value == 1 {
						stream.Set(6, dirHash.Sum(nil))
					}
				}
				r.Set(13, streams.Value)
			}
		}
		page.Set(5, rows.Value)
		raw, e := f.EncodeFields(page)
		if e != nil || len(raw) != n {
			t.Fatalf("poison metadata size %d/%d: %v", len(raw), n, e)
		}
		copy(b[off+f.FrameSize:], raw)
		sum := sha256.Sum256(raw)
		copy(h[48:80], sum[:])
		headerSum := sha256.Sum256(h[:80])
		copy(h[80:96], headerSum[:16])
		if kind.Value == 1 {
			dirHash.Write(b[off : off+f.FrameSize+n])
		}
		if kind.Value == 6 {
			root = sum
		}
		off += f.FrameSize + n
	}
	prefix := sha256.Sum256(b[:start])
	index := sha256.Sum256(b[start:uint64(len(b)-f.FooterSize)])
	copy(foot[64:96], prefix[:])
	copy(foot[96:128], index[:])
	copy(foot[128:160], root[:])
	footer := sha256.Sum256(foot[:160])
	copy(foot[160:], footer[:])
	sum := sha256.Sum256(b)
	o.SHA256 = st.Hex(sum)
	row = row.Clone()
	row.Set(3, sum)
	row.Set(16, index)
	if e = os.WriteFile(p, b, 0640); e != nil {
		t.Fatal(e)
	}
	return o, row
}
