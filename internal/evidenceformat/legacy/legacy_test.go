package legacy

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	fev "github.com/mohammadali-al/fleet-control-monitoring-platform/internal/evidenceformat"
)

func syntheticRecord() string {
	return fmt.Sprintf(`{"session_id":"session","timestamp":"0001-01-01T00:00:00Z","protocol":"TCP","src":"[2001:0db8::1]:00080","dst":"[2001:db8::2]:443","flags":"ACK,SYN","seq":0,"ack":null,"window":0,"payload_status":"full","payload_bytes_full":0,"payload_sha256":"%X","payload_head":"","src_ip_used":"::ffff:192.0.2.1","maneuver_id":"m","run_id":"r","item_id":"i","replica":-1,"future":{"huge":184467440737095516160123,"decimal":1.2300e+40,"nested":[null,true,"text"]}}`, sha256.Sum256(nil))
}
func TestRecordLogicalRoundTripAndUnknownNumbers(t *testing.T) {
	b := []byte(syntheticRecord())
	r, e := ParseRecord(b)
	if e != nil {
		t.Fatal(e)
	}
	dto, e := ToLegacyDTO(r)
	if e != nil {
		t.Fatal(e)
	}
	again, e := FromLegacyDTO(dto)
	if e != nil {
		t.Fatal(e)
	}
	a, _ := fev.EncodeFields(r.Fields)
	c, _ := fev.EncodeFields(again.Fields)
	if !bytes.Equal(a, c) {
		t.Fatal("logical fields changed")
	}
	original, e := object(b)
	if e != nil {
		t.Fatal(e)
	}
	if !reflect.DeepEqual(original, dto) {
		t.Fatalf("DTO changed\n%s\n%s", original, dto)
	}
	if !bytes.Contains(dto["future"], []byte("184467440737095516160123")) || !bytes.Contains(dto["future"], []byte("1.2300e+40")) {
		t.Fatal("numeric precision lost")
	}
	if _, ok := r.Fields[7]; !ok {
		t.Fatal("present zero lost")
	}
	if v, _ := fev.Get[uint32](r.Fields, 8); !v.Null {
		t.Fatal("null lost")
	}
	if v, _ := fev.Get[fev.Timestamp](r.Fields, 2); v.Value.Seconds != -62135596800 {
		t.Fatal("Go zero timestamp wrapped")
	}
	if e = r.Fields.Set(1024, "binary extension"); e != nil {
		t.Fatal(e)
	}
	if _, e = ToLegacyDTO(r); e == nil {
		t.Fatal("binary extension silently discarded")
	}
}
func TestLegacyMalformedAndNullable(t *testing.T) {
	for _, s := range []string{`{"session_id":"a","session_id":"b"}`, `{"future":{"x":1,"x":2}}`, `{"protocol":7}`, `{"payload_status":7}`, `{"payload_bytes_full":-1}`, `{"seq":4294967296}`, `{"timestamp":"2924-01-01T00:00:00Z","payload_sha256":"not-a-hash"}`, `{"payload_head":"not-base64"}`, `{"future":` + strings.Repeat("[", 20) + "0" + strings.Repeat("]", 20) + "}"} {
		if _, e := ParseRecord([]byte(s)); e == nil {
			t.Fatalf("invalid accepted %s", s)
		}
	}
	r, e := ParseRecord([]byte(`{"protocol":null,"timestamp":null,"replica":null,"payload_head":null,"session_id":"","flags":"","payload_status":"unknown"}`))
	if e != nil {
		t.Fatal(e)
	}
	dto, e := ToLegacyDTO(r)
	if e != nil {
		t.Fatal(e)
	}
	if string(dto["protocol"]) != "null" || string(dto["session_id"]) != `""` {
		t.Fatal("null/empty collapsed")
	}
	it, e := NewRecordIterator(context.Background(), strings.NewReader(syntheticRecord()+"\n"+syntheticRecord()), 2)
	if e != nil {
		t.Fatal(e)
	}
	for i := 0; i < 2; i++ {
		if _, e = it.Next(); e != nil {
			t.Fatal(e)
		}
	}
	if _, e = it.Next(); e != io.EOF {
		t.Fatal(e)
	}
}

func TestLegacyDTORejectsSourceSchemaLoss(t *testing.T) {
	r, e := ParseRecord([]byte(syntheticRecord()))
	if e != nil {
		t.Fatal(e)
	}
	if e = r.Fields.Set(23, uint64(2)); e != nil {
		t.Fatal(e)
	}
	if _, e = ToLegacyDTO(r); !errors.Is(e, fev.UnsupportedFeature) {
		t.Fatalf("source_schema must not be silently dropped: %v", e)
	}
}
func manifestSource(schema int) string {
	d := sha256.Sum256([]byte("legacy bytes"))
	members := []string{}
	for i := 0; i < 600; i++ {
		members = append(members, fmt.Sprintf("s%d", i))
	}
	b, _ := json.Marshal(members)
	return fmt.Sprintf(`{"segments":[{"session_id":"","file":"seg-1.ndjson","sha256":"%x","bytes":100,"records":2,"dropped":0,"start_time":"2026-01-01T00:00:02.000000001Z","end_time":"2026-01-01T00:00:01.000000001Z","schema_version":%d,"compression":"none","session":"_mixed","sessions":%s,"path":"_mixed/seg-1.ndjson","future":999999999999999999999999}],"machine":"m1","schema_version":%d,"future":{"integer":184467440737095516160123}}`, d, schema, b, schema)
}
func TestWorkerArchiveManifestSchemasAndPagination(t *testing.T) {
	for _, schema := range []int{1, 2} {
		for _, archive := range []bool{false, true} {
			t.Run(fmt.Sprintf("%d-%t", schema, archive), func(t *testing.T) {
				it, e := NewManifestIterator(context.Background(), strings.NewReader(manifestSource(schema)), archive, 1000)
				if e != nil {
					t.Fatal(e)
				}
				v, e := fev.Get[uint64](it.Identity, 2)
				if e != nil || v.Value != uint64(schema) {
					t.Fatal(e)
				}
				var buf bytes.Buffer
				kind := fev.WorkerManifest
				if archive {
					kind = fev.ArchiveManifest
				}
				fin, e := fev.WriteManifest(context.Background(), &buf, kind, it.Pages(), fev.Limits{})
				if e != nil {
					t.Fatal(e)
				}
				reader, e := fev.ReadManifest(context.Background(), bytes.NewReader(buf.Bytes()), fev.Limits{})
				if e != nil {
					t.Fatal(e)
				}
				pages := 0
				members := 0
				for {
					p, e := reader.NextPage()
					if e == io.EOF {
						break
					}
					if e != nil {
						t.Fatal(e)
					}
					rows, e := fev.Get[[]fev.Fields](p, 3)
					if e != nil {
						t.Fatal(e)
					}
					k, _ := fev.Get[uint64](p, 1)
					if k.Value == 2 {
						row := rows.Value[0]
						disc, _ := fev.Get[uint64](row, 253)
						if disc.Value == 0 {
							v, _ := fev.Get[[]string](row, 20)
							members += len(v.Value)
							for _, id := range []uint32{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 19, 20, 21, 254} {
								if _, ok := row[id]; !ok {
									t.Fatalf("segment field %d lost", id)
								}
							}
						} else {
							v, _ := fev.Get[[]string](row, 3)
							members += len(v.Value)
						}
					}
					pages++
				}
				if members != 600 || pages != 4 || reader.Digest != fin.SHA256 {
					t.Fatalf("members%d pages%d", members, pages)
				}
				path := filepath.Join("testdata", fmt.Sprintf("manifest-%d-%t.cbor", schema, archive))
				if os.Getenv("FEV_UPDATE_GOLDEN") == "1" {
					if e = os.MkdirAll("testdata", 0755); e != nil {
						t.Fatal(e)
					}
					if e = os.WriteFile(path, buf.Bytes(), 0644); e != nil {
						t.Fatal(e)
					}
				}
				gold, e := os.ReadFile(path)
				if e != nil {
					t.Fatal(e)
				}
				if !bytes.Equal(gold, buf.Bytes()) {
					t.Fatal("manifest golden changed")
				}
			})
		}
	}
}
func TestSessionEveryFieldAndOrderedDigests(t *testing.T) {
	a, b := sha256.Sum256([]byte("a")), sha256.Sum256([]byte("b"))
	root := sha256.Sum256([]byte(fmt.Sprintf("%x%x%x", b, a, b)))
	source := fmt.Sprintf(`{"segment_sha256s":["%x","%x","%x"],"schema_version":1,"session_id":"s/unsafe","maneuver_id":"m","run_id":"r","item_id":"i","replica":0,"command":"","user":"op","host":"m1","mode":"replica","agent_start_time":"0001-01-01T00:00:00Z","agent_end_time":"2500-01-01T00:00:00.123456789Z","server_time":null,"clock_offset_ns":-123456789,"records":0,"dropped":7,"session_root_sha256":"%x","agent_signature":"reserved-text","future":184467440737095516160123}`, b, a, b, root)
	it, e := NewSessionIterator(context.Background(), strings.NewReader(source), 100)
	if e != nil {
		t.Fatal(e)
	}
	for id := uint32(1); id <= 19; id++ {
		if _, ok := it.Identity[id]; !ok {
			t.Fatalf("SessionManifest field %d lost", id)
		}
	}
	mode, _ := fev.Get[uint64](it.Identity, 10)
	if mode.Value != 3 {
		t.Fatal("replica not enum3")
	}
	offset, _ := fev.Get[int64](it.Identity, 14)
	if offset.Value != -123456789 {
		t.Fatal("signed offset lost")
	}
	sig, _ := fev.Get[string](it.Identity, 19)
	if sig.Value != "reserved-text" {
		t.Fatal("signature string changed")
	}
	var dst bytes.Buffer
	if _, e = fev.WriteSession(context.Background(), &dst, it.Pages(), fev.Limits{}); e != nil {
		t.Fatal(e)
	}
	r, e := fev.ReadSession(context.Background(), bytes.NewReader(dst.Bytes()), fev.Limits{})
	if e != nil {
		t.Fatal(e)
	}
	digests := []fev.Digest{}
	for {
		p, e := r.NextPage()
		if e == io.EOF {
			break
		}
		if e != nil {
			t.Fatal(e)
		}
		k, _ := fev.Get[uint64](p, 1)
		if k.Value == 3 {
			rows, _ := fev.Get[[]fev.Fields](p, 3)
			v, _ := fev.Get[[]byte](rows.Value[0], 2)
			var d fev.Digest
			copy(d[:], v.Value)
			digests = append(digests, d)
		}
	}
	if !reflect.DeepEqual(digests, []fev.Digest{b, a, b}) {
		t.Fatal("source root ordering changed")
	}
	i := 0
	actual, e := fev.SessionRoot(context.Background(), func() (fev.Digest, error) {
		if i == len(digests) {
			return fev.Digest{}, io.EOF
		}
		d := digests[i]
		i++
		return d, nil
	})
	if e != nil || actual != root {
		t.Fatal("root algorithm changed")
	}
}
func TestSessionOnlyEmptyNullUnknownAndDuplicateArrays(t *testing.T) {
	for _, s := range []string{`{"schema_version":1,"session_id":"s","mode":"","agent_signature":null,"server_time":null,"clock_offset_ns":0,"segment_sha256s":[],"session_root_sha256":""}`, `{"schema_version":1,"session_id":"s","segment_sha256s":null}`, `{"schema_version":1,"session_id":"s"}`} {
		it, e := NewSessionIterator(context.Background(), strings.NewReader(s), 10)
		if e != nil {
			t.Fatal(e)
		}
		var b bytes.Buffer
		if _, e = fev.WriteSession(context.Background(), &b, it.Pages(), fev.Limits{}); e != nil {
			t.Fatal(e)
		}
	}
	for _, s := range []string{`{"segments":[],"segments":[]}`, `{"segments":[{},]}`, `{"segments":[],}`, `{"segments":[]}garbage`} {
		if _, e := NewManifestIterator(context.Background(), strings.NewReader(s), false, 10); e == nil {
			t.Fatal("invalid manifest accepted")
		}
	}
}
func FuzzLegacyRecord(f *testing.F) {
	f.Add([]byte(syntheticRecord()))
	f.Add([]byte(`{"future":184467440737095516160123}`))
	f.Fuzz(func(t *testing.T, b []byte) {
		if len(b) > 64<<10 {
			return
		}
		r, e := ParseRecord(b)
		if e == nil {
			dto, e := ToLegacyDTO(r)
			if e == nil {
				again, e := FromLegacyDTO(dto)
				if e != nil {
					t.Fatal(e)
				}
				a, _ := fev.EncodeFields(r.Fields)
				c, _ := fev.EncodeFields(again.Fields)
				if !bytes.Equal(a, c) {
					t.Fatal("legacy precision/presence changed")
				}
			}
		}
	})
}
func FuzzLegacyMetadata(f *testing.F) {
	f.Add([]byte(`{"schema_version":1,"segments":[]}`))
	f.Add([]byte(manifestSource(2)))
	f.Fuzz(func(t *testing.T, b []byte) {
		if len(b) > 64<<10 {
			return
		}
		it, e := NewManifestIterator(context.Background(), bytes.NewReader(b), true, 1000)
		if e == nil {
			_, _ = fev.WriteManifest(context.Background(), io.Discard, fev.ArchiveManifest, it.Pages(), fev.Limits{WorkBytes: 4 << 20, Rows: 4000})
		}
	})
}
