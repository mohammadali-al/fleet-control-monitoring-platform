package evidenceformat

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"io"
	"math/rand"
	"os"
	"testing"
	"time"
)

// Match capture.Record's same-policy NDJSON representation without importing
// runtime packages into this standalone codec. All optional scalars are nonzero;
// empty payload_head is absent in both representations.
type benchmarkJSONRecord struct {
	SessionID        string    `json:"session_id"`
	Timestamp        time.Time `json:"timestamp"`
	Protocol         string    `json:"protocol"`
	Src              string    `json:"src"`
	Dst              string    `json:"dst"`
	Flags            string    `json:"flags"`
	Seq              uint32    `json:"seq,omitempty"`
	Ack              uint32    `json:"ack,omitempty"`
	Window           uint16    `json:"window,omitempty"`
	PayloadStatus    string    `json:"payload_status"`
	PayloadBytesFull int       `json:"payload_bytes_full"`
	PayloadSHA256    string    `json:"payload_sha256"`
	PayloadHead      []byte    `json:"payload_head,omitempty"`
	SrcIPUsed        string    `json:"src_ip_used"`
	ManeuverID       string    `json:"maneuver_id,omitempty"`
	RunID            string    `json:"run_id,omitempty"`
	ItemID           string    `json:"item_id,omitempty"`
	Replica          int       `json:"replica,omitempty"`
}

type benchmarkScratchStats struct{ live, peak, written uint64 }
type benchmarkScratch struct {
	*os.File
	stats *benchmarkScratchStats
	bytes uint64
}

func (s *benchmarkScratch) Write(b []byte) (int, error) {
	n, e := s.File.Write(b)
	s.bytes += uint64(n)
	s.stats.live += uint64(n)
	s.stats.written += uint64(n)
	if s.stats.live > s.stats.peak {
		s.stats.peak = s.stats.live
	}
	return n, e
}
func (s *benchmarkScratch) Close() error {
	e := s.File.Close()
	remove := os.Remove(s.Name())
	s.stats.live -= s.bytes
	if e != nil {
		return e
	}
	return remove
}
func (s *benchmarkScratchStats) factory(dir string) ScratchFactory {
	return func() (Scratch, error) {
		f, e := os.CreateTemp(dir, "binary-")
		if e != nil {
			return nil, e
		}
		return &benchmarkScratch{File: f, stats: s}, nil
	}
}

type benchmarkCorpus struct {
	records                            []Record
	jsonRecords                        []benchmarkJSONRecord
	ndjson, plain, fev                 []byte
	index, scratchPeak, scratchWritten uint64
}

func makeBenchmarkCorpus(b *testing.B, kind, dir string) benchmarkCorpus {
	b.Helper()
	var c benchmarkCorpus
	rng := rand.New(rand.NewSource(103))
	for i := 0; i < 256; i++ {
		var payload []byte
		if kind != "empty" {
			payload = bytes.Repeat([]byte("abcdefgh"), 512)
			if kind == "entropy" {
				_, _ = rng.Read(payload)
			}
		}
		r := fixture(b, "synthetic-session", 1767225600+int64(i/64), payload)
		mustSet(b, r.Fields, 7, uint32(1))
		mustSet(b, r.Fields, 18, int64(1))
		if len(payload) == 0 {
			delete(r.Fields, 13)
		}
		digest := sha256.Sum256(payload)
		c.records = append(c.records, r)
		c.jsonRecords = append(c.jsonRecords, benchmarkJSONRecord{
			SessionID: "synthetic-session", Timestamp: time.Unix(1767225600+int64(i/64), 17).UTC(), Protocol: "TCP", Src: "192.0.2.1:1234", Dst: "198.51.100.2:443", Flags: "SYN,ACK", Seq: 1, Ack: 7, Window: 1024, PayloadStatus: "full", PayloadBytesFull: len(payload), PayloadSHA256: hex.EncodeToString(digest[:]), PayloadHead: payload, SrcIPUsed: "192.0.2.1", ManeuverID: "maneuver", RunID: "run", ItemID: "item", Replica: 1,
		})
	}
	var j, plain bytes.Buffer
	for i, r := range c.records {
		if e := json.NewEncoder(&j).Encode(c.jsonRecords[i]); e != nil {
			b.Fatal(e)
		}
		wire, e := EncodeFields(r.Fields)
		if e != nil {
			b.Fatal(e)
		}
		var head [4]byte
		binary.LittleEndian.PutUint32(head[:], uint32(len(wire)))
		plain.Write(head[:])
		plain.Write(wire)
	}
	c.ndjson, c.plain = j.Bytes(), plain.Bytes()
	stats := &benchmarkScratchStats{}
	c.fev = encodeBenchmarkFEV(b, c.records, stats.factory(dir))
	c.scratchPeak, c.scratchWritten = stats.peak, stats.written
	f, e := parseFooter(c.fev[len(c.fev)-FooterSize:], uint64(len(c.fev)))
	if e != nil {
		b.Fatal(e)
	}
	c.index = f.length
	return c
}

func encodeBenchmarkFEV(b *testing.B, records []Record, scratch ScratchFactory) []byte {
	b.Helper()
	var dst bytes.Buffer
	w, e := NewWriter(testContext, &dst, Header{LogicalID: sha256.Sum256([]byte("benchmark"))}, WriterOptions{}, scratch)
	if e != nil {
		b.Fatal(e)
	}
	defer w.Abort()
	for _, r := range records {
		if e = w.Append(r); e != nil {
			b.Fatal(e)
		}
	}
	if _, e = w.Finalize(Metadata{Machine: Value[string]{Present: true, Value: "synthetic-machine"}, Completeness: 1}); e != nil {
		b.Fatal(e)
	}
	return dst.Bytes()
}

// NDJSON and plain CBOR time record serialization only; FEV times the complete
// validated container, including summary construction, spill I/O and checksums.
// The separate index metric makes this difference explicit rather than hiding it
// in the size or claiming these CPU measurements perform identical work.
func BenchmarkEvidenceEncode(b *testing.B) {
	for _, kind := range []string{"empty", "repetitive", "entropy"} {
		b.Run(kind, func(b *testing.B) {
			dir := b.TempDir()
			c := makeBenchmarkCorpus(b, kind, dir)
			for _, format := range []string{"NDJSON", "CBOR", "FEV"} {
				b.Run(format, func(b *testing.B) {
					b.ReportAllocs()
					b.ResetTimer()
					for n := 0; n < b.N; n++ {
						switch format {
						case "NDJSON":
							var dst bytes.Buffer
							encoder := json.NewEncoder(&dst)
							for _, r := range c.jsonRecords {
								if e := encoder.Encode(r); e != nil {
									b.Fatal(e)
								}
							}
						case "CBOR":
							var dst bytes.Buffer
							for _, r := range c.records {
								wire, e := EncodeFields(r.Fields)
								if e != nil {
									b.Fatal(e)
								}
								var head [4]byte
								binary.LittleEndian.PutUint32(head[:], uint32(len(wire)))
								dst.Write(head[:])
								dst.Write(wire)
							}
						case "FEV":
							stats := &benchmarkScratchStats{}
							_ = encodeBenchmarkFEV(b, c.records, stats.factory(dir))
							if stats.live != 0 {
								b.Fatal("scratch leaked")
							}
						}
					}
					b.StopTimer()
					size := len(c.ndjson)
					if format == "CBOR" {
						size = len(c.plain)
					}
					if format == "FEV" {
						size = len(c.fev)
						b.ReportMetric(float64(c.index), "index-B/op")
						b.ReportMetric(float64(c.scratchPeak), "scratch-peak-B/op")
						b.ReportMetric(float64(c.scratchWritten), "scratch-write-B/op")
					}
					b.ReportMetric(float64(size), "stored-B/op")
					b.ReportMetric(float64(len(c.records)), "records/op")
				})
			}
		})
	}
}

func BenchmarkEvidenceDecode(b *testing.B) {
	for _, kind := range []string{"empty", "repetitive", "entropy"} {
		b.Run(kind, func(b *testing.B) {
			dir := b.TempDir()
			c := makeBenchmarkCorpus(b, kind, dir)
			for _, format := range []string{"NDJSON", "CBOR", "FEV", "Metadata"} {
				b.Run(format, func(b *testing.B) {
					b.ReportAllocs()
					b.ResetTimer()
					for n := 0; n < b.N; n++ {
						switch format {
						case "NDJSON":
							s := bufio.NewScanner(bytes.NewReader(c.ndjson))
							s.Buffer(make([]byte, 8192), MaxRecord)
							for s.Scan() {
								var r benchmarkJSONRecord
								if e := json.Unmarshal(s.Bytes(), &r); e != nil {
									b.Fatal(e)
								}
							}
							if e := s.Err(); e != nil {
								b.Fatal(e)
							}
						case "CBOR":
							r := bytes.NewReader(c.plain)
							for r.Len() > 0 {
								var head [4]byte
								if _, e := io.ReadFull(r, head[:]); e != nil {
									b.Fatal(e)
								}
								raw := make([]byte, binary.LittleEndian.Uint32(head[:]))
								if _, e := io.ReadFull(r, raw); e != nil {
									b.Fatal(e)
								}
								if _, e := DecodeFields(raw); e != nil {
									b.Fatal(e)
								}
							}
						case "FEV":
							stats := &benchmarkScratchStats{}
							p, e := NewPacketReader(testContext, bytes.NewReader(c.fev), Limits{}, stats.factory(dir))
							if e != nil {
								b.Fatal(e)
							}
							_, e = p.Finish()
							_ = p.Close()
							if e != nil {
								b.Fatal(e)
							}
							if stats.live != 0 {
								b.Fatal("scratch leaked")
							}
						case "Metadata":
							stats := &benchmarkScratchStats{}
							m, e := OpenMetadata(testContext, bytes.NewReader(c.fev), int64(len(c.fev)), Limits{}, stats.factory(dir))
							if e != nil {
								b.Fatal(e)
							}
							q, e := m.Query(testContext, Query{})
							if e != nil || q.Records != 256 {
								b.Fatalf("query %+v: %v", q, e)
							}
							if stats.live != 0 {
								b.Fatal("scratch leaked")
							}
						}
					}
					b.StopTimer()
					b.ReportMetric(256, "records/op")
				})
			}
		})
	}
}
