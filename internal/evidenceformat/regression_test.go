package evidenceformat

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
)

// forgeIndex keeps all framing/stream/footer checksums valid while altering
// semantic metadata. This distinguishes semantic validation from hash validation.
func forgeIndex(t *testing.T, data []byte, mutate func(uint64, Fields)) []byte {
	t.Helper()
	foot, e := parseFooter(data[len(data)-FooterSize:], uint64(len(data)))
	if e != nil {
		t.Fatal(e)
	}
	out := append([]byte(nil), data[:foot.start]...)
	r := bytes.NewReader(data)
	indexHash := sha256.New()
	streamHash := sha256.New()
	var kind, start, pages, rows, streamBytes uint64
	var descs []Fields
	var rootDigest Digest
	finish := func() {
		if kind == 0 || kind == 6 {
			return
		}
		descs = append(descs, fields(uint32(1), kind, uint32(2), start, uint32(3), pages, uint32(4), rows, uint32(5), streamBytes, uint32(6), streamHash.Sum(nil)))
		streamHash.Reset()
		pages = 0
		rows = 0
		streamBytes = 0
	}
	for off := foot.start; off < foot.start+foot.length; {
		fr, p, next, _, e := readIndexPage(r, off, foot.start+foot.length)
		if e != nil {
			t.Fatal(e)
		}
		k, _ := uintAt(p, 1)
		if k != kind {
			finish()
			kind = k
			start = uint64(len(out))
		}
		a, _ := Get[[]Fields](p, 5)
		for _, row := range a.Value {
			mutate(k, row)
		}
		if k == 6 {
			mustSet(t, a.Value[0], 13, descs)
		}
		mustSet(t, p, 5, a.Value)
		body, e := EncodeFields(p)
		if e != nil {
			t.Fatal(e)
		}
		digest := sha256.Sum256(body)
		fr.digest = digest
		fr.c = uint64(len(body))
		fr.u = fr.c
		head := frameBytes(fr)
		out = append(out, head...)
		out = append(out, body...)
		indexHash.Write(head)
		indexHash.Write(body)
		streamHash.Write(head)
		streamHash.Write(body)
		pages++
		rows += uint64(len(a.Value))
		streamBytes += uint64(len(head) + len(body))
		if k == 6 {
			rootDigest = digest
		}
		off = next
	}
	foot.size = uint64(len(out)) + FooterSize
	foot.length = uint64(len(out)) - foot.start
	copy(foot.index[:], indexHash.Sum(nil))
	foot.root = rootDigest
	return append(out, footerBytes(foot)...)
}
func TestObservedDirectoryAndSessionBinReconciliation(t *testing.T) {
	records := []Record{fixture(t, "s", 0, nil), fixture(t, "s", 1, nil)}
	data, _, factory := buildFixture(t, records, WriterOptions{}, Metadata{})
	lie := forgeIndex(t, data, func(k uint64, f Fields) {
		if k == 1 {
			d := sha256.Sum256([]byte("wrong-packet-digest"))
			mustSet(t, f, 8, d[:])
		}
	})
	if _, e := OpenMetadata(testContext, bytes.NewReader(lie), int64(len(lie)), Limits{}, factory); e != nil {
		t.Fatalf("opaque metadata should not inspect packets: %v", e)
	}
	p, e := NewPacketReader(testContext, bytes.NewReader(lie), Limits{}, factory)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = p.Finish(); e == nil {
		t.Fatal("directory did not match observed frame")
	}
	lie = forgeIndex(t, data, func(k uint64, f Fields) {
		if k == 4 {
			n, _ := uintAt(f, 2)
			if n == 0 {
				mustSet(t, f, 3, uint64(0))
			}
		}
		if k == 6 {
			mustSet(t, f, 20, uint64(1))
		}
	})
	if _, e := OpenMetadata(testContext, bytes.NewReader(lie), int64(len(lie)), Limits{}, factory); e == nil {
		t.Fatal("contradictory session missing-time count accepted")
	}
	lie = forgeIndex(t, data, func(k uint64, f Fields) {
		if k == 2 {
			mustSet(t, f, 14, uint64(3))
		}
	})
	if _, e := OpenMetadata(testContext, bytes.NewReader(lie), int64(len(lie)), Limits{}, factory); e == nil {
		t.Fatal("missing count above records")
	}
}
func TestDocumentPagesRoundTripAndGolden(t *testing.T) {
	digest := sha256.Sum256(nil)
	identity := fields(uint32(1), uint64(1), uint32(2), "zero", uint32(3), "", uint32(4), "", uint32(5), "", uint32(6), int64(0), uint32(7), "", uint32(8), "op", uint32(9), "host", uint32(10), uint64(3), uint32(11), Timestamp{Seconds: -62135596800}, uint32(12), Timestamp{}, uint32(13), nil, uint32(14), int64(-900), uint32(15), uint64(0), uint32(16), uint64(9), uint32(17), fields(uint32(1), uint64(0), uint32(2), nil), uint32(18), digest[:], uint32(19), "reserved-string", uint32(21), []uint64{1, 0}, uint32(22), uint64(1), uint32(1024), "identity-future")
	page := fields(uint32(1), uint64(1), uint32(2), uint64(0), uint32(3), []Fields{identity}, uint32(1025), "page-future")
	var data bytes.Buffer
	done := false
	source := func(context.Context) (Fields, error) {
		if done {
			return nil, io.EOF
		}
		done = true
		return page, nil
	}
	fin, e := WriteSession(testContext, &data, source, Limits{})
	if e != nil {
		t.Fatal(e)
	}
	r, e := ReadSession(testContext, bytes.NewReader(data.Bytes()), Limits{})
	if e != nil {
		t.Fatal(e)
	}
	got, e := r.NextPage()
	if e != nil {
		t.Fatal(e)
	}
	a, _ := EncodeFields(page)
	b, _ := EncodeFields(got)
	if !bytes.Equal(a, b) {
		t.Fatal("page/identity extensions lost")
	}
	if e = r.Finish(); e != nil {
		t.Fatal(e)
	}
	if r.Digest != fin.SHA256 {
		t.Fatal("document physical hash")
	}
	var copy bytes.Buffer
	again, e := ReadSession(testContext, bytes.NewReader(data.Bytes()), Limits{})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = WriteSession(testContext, &copy, func(context.Context) (Fields, error) { return again.NextPage() }, Limits{}); e != nil {
		t.Fatal(e)
	}
	if !bytes.Equal(copy.Bytes(), data.Bytes()) {
		t.Fatal("metadata reencoding lost fields")
	}
	path := filepath.Join("testdata", "zero-session.cbor")
	if os.Getenv("FEV_UPDATE_GOLDEN") == "1" {
		if e = os.WriteFile(path, data.Bytes(), 0644); e != nil {
			t.Fatal(e)
		}
	}
	want, e := os.ReadFile(path)
	if e != nil {
		t.Fatal(e)
	}
	if !bytes.Equal(want, data.Bytes()) {
		t.Fatal("session golden changed")
	}
	for _, n := range []int{0, 63, len(want) - 1} {
		d, e := ReadSession(testContext, bytes.NewReader(want[:n]), Limits{})
		if e == nil {
			e = d.Finish()
		}
		if e == nil {
			t.Fatal("truncated metadata accepted")
		}
	}
}
func TestExternalMergeCancellationAndShortWrites(t *testing.T) {
	factory, tracker := scratchFor(t)
	budget := diskBudget{max: 32 << 20}
	s := newSort(testContext, factory, &budget, MaxRow*2)
	defer s.close()
	for i := 0; i < 6000; i++ {
		key := []byte{byte(i >> 8), byte(i)}
		if e := s.put(key, bytes.Repeat([]byte{7}, 1800)); e != nil {
			t.Fatal(e)
		}
	}
	r, e := s.finish()
	if e != nil {
		t.Fatal(e)
	}
	last := []byte{}
	count := 0
	for {
		x, e := readItem(r.s)
		if e == io.EOF {
			break
		}
		if e != nil {
			t.Fatal(e)
		}
		if bytes.Compare(last, x.k) > 0 {
			t.Fatal("merge order")
		}
		last = x.k
		count++
	}
	r.close()
	if count != 6000 || tracker.live != 0 || budget.used != 0 {
		t.Fatalf("count%d live%d used%d", count, tracker.live, budget.used)
	}
	ctx, cancel := context.WithCancel(testContext)
	cancel()
	if _, e = NewWriter(ctx, &bytes.Buffer{}, Header{}, WriterOptions{}, factory); e != nil && !errors.Is(e, context.Canceled) {
		t.Fatal(e)
	}
	w, e := NewWriter(testContext, shortWriter{}, Header{}, WriterOptions{}, factory)
	if e == nil {
		_ = w.Abort()
		t.Fatal("short header write accepted")
	}
}

type shortWriter struct{}

func (shortWriter) Write(b []byte) (int, error) { return len(b) - 1, nil }
func TestModesAndSourceBoundary(t *testing.T) {
	if enc.err != nil || dec.err != nil {
		t.Fatalf("codec modes %v %v", enc.err, dec.err)
	}
	for _, p := range []string{"auxiliary.go", "compression.go", "types.go", "record.go", "frame.go", "reader.go", "writer.go", "metadata.go", "schema.go", "query.go", "sort.go", "summary.go", "document.go", "cbor.go"} {
		b, e := os.ReadFile(p)
		if e != nil {
			t.Fatal(e)
		}
		for _, bad := range [][]byte{[]byte(" zstd.NewReader"), []byte(".DecodeAll("), []byte("panic(")} {
			if bytes.Contains(b, bad) {
				t.Fatalf("prohibited own-code call in %s", p)
			}
		}
	}
}
