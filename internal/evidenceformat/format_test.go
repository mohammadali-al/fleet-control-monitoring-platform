package evidenceformat

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/fxamacker/cbor/v2"
	stdzstd "github.com/mohammadali-al/fleet-control-monitoring-platform/internal/evidenceformat/internal/stdzstd"
)

var testContext = context.Background()

type tempScratch struct {
	*os.File
	path  string
	owner *scratchTracker
}

func (s *tempScratch) Close() error {
	e := s.File.Close()
	e2 := os.Remove(s.path)
	s.owner.live--
	if e != nil {
		return e
	}
	return e2
}

type scratchTracker struct {
	t    testing.TB
	dir  string
	live int
}

func scratchFor(t testing.TB) (ScratchFactory, *scratchTracker) {
	t.Helper()
	s := &scratchTracker{t: t, dir: t.TempDir()}
	t.Cleanup(func() {
		if s.live != 0 {
			t.Errorf("leaked %d scratch streams", s.live)
		}
	})
	return func() (Scratch, error) {
		f, e := os.CreateTemp(s.dir, "binary-*")
		if e != nil {
			return nil, e
		}
		s.live++
		return &tempScratch{f, f.Name(), s}, nil
	}, s
}
func mustSet(t testing.TB, f Fields, k uint32, v any) {
	t.Helper()
	if e := f.Set(k, v); e != nil {
		t.Fatal(e)
	}
}
func fixture(t testing.TB, session string, second int64, payload []byte) Record {
	t.Helper()
	sum := sha256.Sum256(payload)
	f := fields(uint32(1), session, uint32(2), Timestamp{Seconds: second, Nanos: 17}, uint32(3), uint64(1), uint32(4), Endpoint("192.0.2.1:1234"), uint32(5), Endpoint("198.51.100.2:443"), uint32(6), Flags("TCP", "SYN,ACK"), uint32(7), uint32(0), uint32(8), uint32(7), uint32(9), uint16(1024), uint32(10), uint64(1), uint32(11), uint64(len(payload)), uint32(12), sum[:], uint32(13), payload, uint32(14), Address("192.0.2.1"), uint32(15), "maneuver", uint32(16), "run", uint32(17), "item", uint32(18), int64(0))
	return Record{Fields: f}
}
func buildFixture(t testing.TB, records []Record, opts WriterOptions, meta Metadata) ([]byte, Finalized, ScratchFactory) {
	t.Helper()
	factory, _ := scratchFor(t)
	var out bytes.Buffer
	id := sha256.Sum256([]byte("synthetic-logical-id"))
	w, e := NewWriter(testContext, &out, Header{LogicalID: id}, opts, factory)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { _ = w.Abort() })
	for _, r := range records {
		if e = w.Append(r); e != nil {
			t.Fatal(e)
		}
	}
	if !meta.Machine.Present {
		meta.Machine = Value[string]{Present: true, Value: "m1"}
	}
	if meta.Completeness == 0 {
		meta.Completeness = 1
	}
	result, e := w.Finalize(meta)
	if e != nil {
		t.Fatal(e)
	}
	return out.Bytes(), result, factory
}
func roundTrip(t testing.TB, data []byte, records []Record, factory ScratchFactory) {
	t.Helper()
	p, e := NewPacketReader(testContext, bytes.NewReader(data), Limits{}, factory)
	if e != nil {
		t.Fatal(e)
	}
	defer p.Close()
	for i, want := range records {
		got, e := p.Next()
		if e != nil {
			t.Fatalf("record%d: %v", i, e)
		}
		a, _ := EncodeFields(got.Fields)
		b, _ := EncodeFields(want.Fields)
		if !bytes.Equal(a, b) {
			t.Fatalf("record%d changed fields", i)
		}
		a, _ = EncodeFields(got.Context)
		b, _ = EncodeFields(want.Context)
		if !bytes.Equal(a, b) && !(len(got.Context) == 0 && len(want.Context) == 0) {
			t.Fatalf("record%d changed context", i)
		}
	}
	if _, e = p.Next(); e != io.EOF {
		t.Fatalf("record eof: %v", e)
	}
	fin, e := p.Finish()
	if e != nil {
		t.Fatal(e)
	}
	sum := sha256.Sum256(data)
	if fin.SHA256 != sum || fin.Bytes != uint64(len(data)) {
		t.Fatal("wrong physical digest")
	}
}
func TestRecordContainerGolden(t *testing.T) {
	records := []Record{fixture(t, "one", 2, []byte("full")), fixture(t, "two", -2, nil), fixture(t, "one", 1, bytes.Repeat([]byte("payload"), 800))}
	trimmed := records[2].Fields
	mustSet(t, trimmed, 10, uint64(2))
	mustSet(t, trimmed, 13, bytes.Repeat([]byte("payload"), 800)[:4096])
	ipv6 := fixture(t, "two", 0, []byte{0, 255})
	mustSet(t, ipv6.Fields, 3, uint64(3))
	mustSet(t, ipv6.Fields, 4, Endpoint("2001:db8::1"))
	mustSet(t, ipv6.Fields, 5, Endpoint("2001:db8::2"))
	mustSet(t, ipv6.Fields, 6, Flags("ICMP", "128/0"))
	mustSet(t, ipv6.Fields, 14, Address("::ffff:192.0.2.1"))
	delete(ipv6.Fields, 7)
	records = append(records, ipv6)
	mustSet(t, records[0].Fields, 1024, cbor.Tag{Number: 100, Content: []any{uint64(math.MaxUint64), "future"}})
	records[0].Context = fields(uint32(1025), "context-future")
	data, fin, factory := buildFixture(t, records, WriterOptions{Limits: Limits{BlockTarget: 1024}}, Metadata{RootExtensions: fields(uint32(1024), "root-future"), RootPageExtensions: fields(uint32(1025), "root-page-future"), PageExtensions: func(context.Context, uint64, uint64) (Fields, error) { return fields(uint32(1026), true), nil }, RowExtensions: func(_ context.Context, _ uint64, _ Fields) (Fields, error) {
		return fields(uint32(1027), uint64(0)), nil
	}})
	roundTrip(t, data, records, factory)
	m, e := OpenMetadata(testContext, bytes.NewReader(data), int64(len(data)), Limits{}, factory)
	if e != nil {
		t.Fatal(e)
	}
	if _, ok := m.Root[1024]; !ok {
		t.Fatal("root extension lost")
	}
	if _, ok := m.RootPage[1025]; !ok {
		t.Fatal("root page extension lost")
	}
	it, _ := m.Iterate(testContext, 6)
	if _, ok := it.Page[1025]; !ok {
		t.Fatal("root iterator page extension lost")
	}
	path := filepath.Join("testdata", "all-fields.fev")
	hashPath := path + ".sha256"
	if os.Getenv("FEV_UPDATE_GOLDEN") == "1" {
		if e = os.MkdirAll("testdata", 0755); e != nil {
			t.Fatal(e)
		}
		if e = os.WriteFile(path, data, 0644); e != nil {
			t.Fatal(e)
		}
		if e = os.WriteFile(hashPath, []byte(fmt.Sprintf("%x\n", fin.SHA256)), 0644); e != nil {
			t.Fatal(e)
		}
	}
	want, e := os.ReadFile(path)
	if e != nil {
		t.Fatal(e)
	}
	if !bytes.Equal(data, want) {
		t.Fatal("portable golden bytes changed")
	}
	hash, e := os.ReadFile(hashPath)
	if e != nil {
		t.Fatal(e)
	}
	if strings.TrimSpace(string(hash)) != fmt.Sprintf("%x", sha256.Sum256(data)) {
		t.Fatal("golden digest changed")
	}
}
func TestTimestampPresenceAndKnownTags(t *testing.T) {
	for _, ts := range []Timestamp{{Seconds: -62135596800}, {Seconds: -1, Nanos: 999999999}, {Seconds: 0}, {Seconds: 9223372036, Nanos: 854775807}, {Seconds: -9223372037, Nanos: 145224192}, {Seconds: 253402300799, Nanos: 999999999}} {
		b, e := enc.Marshal(ts)
		if e != nil {
			t.Fatal(e)
		}
		var got Timestamp
		if e = dec.Unmarshal(b, &got); e != nil || got != ts {
			t.Fatalf("%v: %v %v", ts, got, e)
		}
	}
	for _, ts := range []Timestamp{{Nanos: 1e9}, {Offset: 86400}, {Seconds: math.MaxInt64}, {Seconds: -62135596800}, {Seconds: 9223372036, Nanos: 854775808}, {Seconds: -9223372037, Nanos: 145224191}} {
		if _, e := ts.UnixNano(); !errors.Is(e, TimeRange) {
			t.Fatalf("invalid UnixNano %v: %v", ts, e)
		}
	}
	f := Fields{}
	mustSet(t, f, 7, uint32(0))
	mustSet(t, f, 8, nil)
	a, _ := Get[uint32](f, 7)
	b, _ := Get[uint32](f, 8)
	c, _ := Get[uint32](f, 9)
	if !a.Present || a.Null || !b.Null || c.Present {
		t.Fatal("presence collapsed")
	}
	r := fixture(t, "s", 0, nil)
	mustSet(t, r.Fields, 7, cbor.Tag{Number: 100, Content: uint32(0)})
	if e := ValidateRecord(r, false); !errors.Is(e, Corrupt) {
		t.Fatalf("known tagged scalar: %v", e)
	}
	r = fixture(t, "s", 0, nil)
	mustSet(t, r.Fields, 2, []any{cbor.Tag{Number: 100, Content: int64(0)}, uint64(0), int64(0)})
	if e := ValidateRecord(r, false); e == nil {
		t.Fatal("nested known tag accepted")
	}
}
func TestEndpointFlagsAndUnknowns(t *testing.T) {
	for _, s := range []string{"192.0.2.1:1234", "[2001:db8::1]:443", "[2001:0db8::1]:443", "192.0.2.1:00080", "::ffff:192.0.2.1", "opaque"} {
		e := Endpoint(s)
		got, err := EndpointText(e)
		if err != nil || got != s {
			t.Fatalf("%s: %s %v", s, got, err)
		}
		if err = validateEndpoint(e, true); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
	for _, s := range []string{"192.0.2.1:1234", "[2001:db8::1]:443"} {
		if _, ok := Endpoint(s)[3]; ok {
			t.Fatal("redundant endpoint text")
		}
	}
	a := Address("192.0.2.1")
	mustSet(t, a, 3, "192.0.2.2")
	if validateAddress(a, true) == nil {
		t.Fatal("contradictory address")
	}
	e := Endpoint("192.0.2.1:80")
	mustSet(t, e, 3, "192.0.2.1:81")
	if validateEndpoint(e, true) == nil {
		t.Fatal("contradictory port")
	}
	flags := Flags("TCP", "ACK,SYN")
	mustSet(t, flags, 1024, "future")
	if err := validateFlags(flags); err != nil {
		t.Fatal(err)
	}
	r := fixture(t, "s", 0, nil)
	mustSet(t, r.Fields, 1024, "optional")
	if err := ValidateRecord(r, false); err != nil {
		t.Fatal(err)
	}
	mustSet(t, r.Fields, 0, []uint32{1024})
	if !errors.Is(ValidateRecord(r, false), UnsupportedFeature) {
		t.Fatal("critical future field accepted")
	}
	delete(r.Fields, 0)
	mustSet(t, r.Fields, math.MaxUint32, 0)
	if ValidateRecord(r, false) == nil {
		t.Fatal("retired field accepted")
	}
	r = fixture(t, "s", 0, nil)
	mustSet(t, r.Fields, 3, uint64(4))
	if !errors.Is(ValidateRecord(r, false), UnsupportedEnum) {
		t.Fatal("unknown enum accepted")
	}
}
func TestAutomaticRollSummaryAndMetadataRanges(t *testing.T) {
	records := []Record{}
	for i := 0; i < 200; i++ {
		r := fixture(t, fmt.Sprintf("s%d", i%3), int64(i%5)-2, []byte("same-flow"))
		records = append(records, r)
	}
	data, _, factory := buildFixture(t, records, WriterOptions{Limits: Limits{BlockTarget: 1024, SortMemory: MaxRow * 2}}, Metadata{})
	roundTrip(t, data, records, factory)
	foot, e := parseFooter(data[len(data)-FooterSize:], uint64(len(data)))
	if e != nil {
		t.Fatal(e)
	}
	guard := &rangeGuard{data: data, start: foot.start, end: uint64(len(data) - FooterSize)}
	m, e := OpenMetadata(testContext, guard, int64(len(data)), Limits{}, factory)
	if e != nil {
		t.Fatal(e)
	}
	if guard.packetReads != 0 {
		t.Fatal("packet read")
	}
	q, e := m.Query(testContext, Query{})
	if e != nil || q.Records != 200 {
		t.Fatalf("total %+v %v", q, e)
	}
	from, to := Timestamp{Seconds: -1}, Timestamp{Seconds: 1}
	q, e = m.Query(testContext, Query{From: &from, To: &to})
	if e != nil || q.Records != 80 {
		t.Fatalf("bin total %+v %v", q, e)
	}
	from.Nanos = 1
	if _, e = m.Query(testContext, Query{From: &from, To: &to}); !errors.Is(e, UnavailableGranularity) {
		t.Fatalf("finer query: %v", e)
	}
	n, e := UnionFlows(testContext, []*MetadataReader{m, m}, nil, Limits{}, factory)
	if e != nil || n != 1 {
		t.Fatalf("union %d %v", n, e)
	}
	s := "s0"
	q, e = m.Query(testContext, Query{Session: &s})
	if e != nil || q.Records != 67 {
		t.Fatalf("session %+v %v", q, e)
	}
	it, _ := m.Iterate(testContext, 4)
	seconds := []int64{}
	for {
		f, e := it.Next()
		if e == io.EOF {
			break
		}
		if e != nil {
			t.Fatal(e)
		}
		bucket, _ := bucketFields(f[1])
		match, _ := bucketMatches(bucket, 1, &s)
		if match {
			v, _ := Get[int64](f, 2)
			seconds = append(seconds, v.Value)
		}
	}
	if !reflect.DeepEqual(seconds, []int64{-2, -1, 0, 1, 2}) {
		t.Fatalf("bin order %v", seconds)
	}
}

type rangeGuard struct {
	data               []byte
	start, end         uint64
	packetReads, reads int
}

func (g *rangeGuard) ReadAt(b []byte, off int64) (int, error) {
	g.reads++
	a := uint64(off)
	z := a + uint64(len(b))
	if !(z <= HeaderSize || a >= g.start && z <= g.end || a >= uint64(len(g.data)-FooterSize)) {
		g.packetReads++
		return 0, fmt.Errorf("forbidden packet range")
	}
	return bytes.NewReader(g.data).ReadAt(b, off)
}
func TestFullPayloadHashAndTrim(t *testing.T) {
	r := fixture(t, "s", 0, []byte("original-full-payload"))
	mustSet(t, r.Fields, 10, uint64(2))
	mustSet(t, r.Fields, 13, []byte("orig"))
	if e := ValidateRecord(r, false); e != nil {
		t.Fatal(e)
	}
	digest, _ := Get[[]byte](r.Fields, 12)
	if hex.EncodeToString(digest.Value) != fmt.Sprintf("%x", sha256.Sum256([]byte("original-full-payload"))) {
		t.Fatal("full hash changed")
	}
	mustSet(t, r.Fields, 10, uint64(1))
	if ValidateRecord(r, false) == nil {
		t.Fatal("full hash mismatch accepted")
	}
}
func TestWriterFileAdmissionAndAggregateGrowth(t *testing.T) {
	factory, _ := scratchFor(t)
	var buf bytes.Buffer
	w, e := NewWriter(testContext, &buf, Header{}, WriterOptions{Limits: Limits{FileBytes: 16 << 20, BlockTarget: MaxDecoded}}, factory)
	if e != nil {
		t.Fatal(e)
	}
	defer w.Abort()
	random := rand.New(rand.NewSource(42))
	accepted := 0
	for i := 0; i < 100; i++ {
		p := make([]byte, 800<<10)
		_, _ = random.Read(p)
		r := fixture(t, "s", int64(i), p)
		e = w.Append(r)
		if errors.Is(e, RollRequired) {
			break
		}
		if e != nil {
			t.Fatal(e)
		}
		accepted++
	}
	if accepted == 0 {
		t.Fatal("no record admitted")
	}
	fin, e := w.Finalize(Metadata{})
	if e != nil || fin.Bytes > 16<<20 || fin.Records != uint64(accepted) {
		t.Fatalf("admitted %d: %+v %v", accepted, fin, e)
	}
	// Counter width growth on near-limit keys must be rejected before admission.
	large := fixture(t, "s", 0, nil)
	mustSet(t, large.Fields, 4, Endpoint(strings.Repeat("x", MaxRow/2-1024)))
	data, _, f := buildFixture(t, []Record{large, large, large, large, large, large, large, large, large, large, large, large, large, large, large, large, large, large, large, large, large, large, large, large}, WriterOptions{Legacy: true}, Metadata{})
	roundTrip(t, data, []Record{large, large, large, large, large, large, large, large, large, large, large, large, large, large, large, large, large, large, large, large, large, large, large, large}, f)
}
func TestRootOrderLogicalIDsAndZeroSession(t *testing.T) {
	a, b := sha256.Sum256([]byte("a")), sha256.Sum256([]byte("b"))
	list := []Digest{b, a, b}
	i := 0
	root, e := SessionRoot(testContext, func() (Digest, error) {
		if i == len(list) {
			return Digest{}, io.EOF
		}
		d := list[i]
		i++
		return d, nil
	})
	if e != nil {
		t.Fatal(e)
	}
	want := sha256.Sum256([]byte(fmt.Sprintf("%x%x%x", b, a, b)))
	if root != want {
		t.Fatal("root reordered")
	}
	i = 0
	if _, e = MappedRoot(testContext, func() (Digest, error) {
		if i == len(list) {
			return Digest{}, io.EOF
		}
		d := list[i]
		i++
		return d, nil
	}, func(Digest) (Digest, error) { return Digest{}, MissingProvenance }); !errors.Is(e, MissingProvenance) {
		t.Fatal(e)
	}
	empty, e := SessionRoot(testContext, func() (Digest, error) { return Digest{}, io.EOF })
	if e != nil || empty != sha256.Sum256(nil) {
		t.Fatal("empty root")
	}
	if SessionFilename("a/../b") != fmt.Sprintf("session-%x.cbor", sha256.Sum256([]byte("a/../b"))) {
		t.Fatal("safe filename")
	}
	m := MachineID("m1")
	if LegacySegmentID(m, a) == LegacySegmentID(m, b) || SessionID(m, "a") == SessionID(m, "b") {
		t.Fatal("logical identity collision")
	}
	data, _, factory := buildFixture(t, nil, WriterOptions{}, Metadata{})
	roundTrip(t, data, nil, factory)
}
func TestLimitsCBORAndVersionFailures(t *testing.T) {
	for _, b := range [][]byte{{0x9b, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff}, {0xa2, 0x01, 0x00, 0x01, 0x01}, {0x9f, 0xff}, {0xa1, 0x18, 0x01, 0x00}, {0x5a, 0xff, 0xff, 0xff, 0xff}, append(bytes.Repeat([]byte{0x81}, 18), 0x00)} {
		if _, e := DecodeFields(b); e == nil {
			t.Fatalf("hostile CBOR %x", b)
		}
	}
	h := headerBytes(Header{})
	le.PutUint16(h[8:], 2)
	if _, e := parseHeader(h); !errors.Is(e, UnsupportedVersion) {
		t.Fatal(e)
	}
	h = headerBytes(Header{})
	le.PutUint16(h[22:], 2)
	if _, e := parseHeader(h); !errors.Is(e, UnsupportedCodec) {
		t.Fatal(e)
	}
	f := frameBytes(frame{typ: 1, count: 1, c: math.MaxUint64, u: 1})
	if _, e := parseFrame(f); !errors.Is(e, LimitExceeded) {
		t.Fatal(e)
	}
	data, _, factory := buildFixture(t, []Record{fixture(t, "s", 0, nil)}, WriterOptions{}, Metadata{})
	for _, n := range []int{0, 1, 95, 96, len(data) - 1, len(data) - FooterSize} {
		p, e := NewPacketReader(testContext, bytes.NewReader(data[:n]), Limits{}, factory)
		if e == nil {
			_, e = p.Finish()
		}
		if e == nil {
			t.Fatalf("truncated %d accepted", n)
		}
	}
	corrupt := append([]byte(nil), data...)
	corrupt[HeaderSize+FrameSize] ^= 1
	p, e := NewPacketReader(testContext, bytes.NewReader(corrupt), Limits{}, factory)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = p.Finish(); e == nil {
		t.Fatal("corrupt block accepted")
	}
}
func ghsaFrame() []byte {
	b := []byte{0x28, 0xb5, 0x2f, 0xfd, 0x00, 0x38, 0x74, 0x06, 0x00, 0x42, 0xb8, 0x32, 0x0d, 0x1a, 0x00, 0x00, 0x00, 0x90, 0xaf, 0xfa, 0xff, 0x03, 0x00, 0x80, 0xff, 0x7f}
	b = append(b, bytes.Repeat([]byte{0xa5, 0x94, 0x52, 0x4a, 0x29}, 37)...)
	b = append(b, []byte{0xa5, 0x94, 0x12, 0x00, 0xad, 0x56, 0x03, 0xee, 0xff, 0xdf, 0xb3, 0x1a, 0x1c, 0x1a, 0x00, 0xe0, 0xff, 0x1f, 0x0f, 0xb1, 0x9c, 0x5a, 0xcf, 0x4d, 0xe4, 0x1d, 0x7b, 0xab, 0x99, 0x5e, 0x01, 0x51, 0xa4, 0x73, 0xd8, 0xb1, 0xf3, 0x39, 0x4b, 0x67, 0xf6, 0xab, 0x1a, 0xab, 0x1a, 0xab, 0x1a}...)
	b = append(b, bytes.Repeat([]byte{0x8c, 0x31, 0xc6, 0x18, 0x63}, 1365)...)
	b = append(b, 0x8c, 0x31)
	b = append(b, bytes.Repeat([]byte{0x63, 0x8c, 0x31, 0xc6, 0x18}, 1365)...)
	b = append(b, 0x63, 0x2c)
	b = append(b, bytes.Repeat([]byte{0x31, 0xc6, 0x18, 0x63, 0x8c}, 1365)...)
	b = append(b, 0x31, 0x46)
	b = append(b, bytes.Repeat([]byte{0x31, 0xc6, 0x18, 0x63, 0x8c}, 1365)...)
	return append(b, 0x31, 0x06, 0x00)
}
func TestZstdGuardsAndAdvisoryDecoder(t *testing.T) {
	z, e := newEncoder()
	if e != nil {
		t.Fatal(e)
	}
	defer z.Close()
	plain := []byte("synthetic")
	b := z.EncodeAll(plain, nil)
	out, e := decodeBlock(b, uint64(len(plain)))
	if e != nil || !bytes.Equal(out, plain) {
		t.Fatal(e)
	}
	for _, bad := range [][]byte{append(append([]byte(nil), b...), b...), b[:len(b)-1], []byte{0x50, 0x2a, 0x4d, 0x18, 0, 0, 0, 0}} {
		if GuardZstd(bad, 9) == nil {
			t.Fatal("invalid frame accepted")
		}
	}
	dict := append([]byte(nil), b...)
	dict[4] |= 1
	if GuardZstd(dict, 9) == nil {
		t.Fatal("dictionary flag accepted")
	}
	window := []byte{0x28, 0xb5, 0x2f, 0xfd, 0x44, 0xff, 0, 0}
	if GuardZstd(window, 256) == nil {
		t.Fatal("huge window accepted")
	}
	bad := ghsaFrame()
	if len(bad) != 0x6baf {
		t.Fatalf("advisory fixture length %d", len(bad))
	}
	if _, e = io.ReadAll(io.LimitReader(stdzstd.NewReader(bytes.NewReader(bad)), MaxDecoded+1)); e == nil {
		t.Log("upstream decoder accepted advisory frame without panic")
	}
	if GuardZstd(bad, 0) == nil {
		t.Fatal("GHSA frame bypassed framing policy")
	}
}
