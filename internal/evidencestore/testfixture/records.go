package testfixture

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	f "github.com/mohammadali-al/fleet-control-monitoring-platform/internal/evidenceformat"
	st "github.com/mohammadali-al/fleet-control-monitoring-platform/internal/evidencestore"
)

// PacketSpec is one synthetic packet record for a controllable .fev segment: a
// session id, a capture time and a full payload. It lets a test fix exact
// per-session record counts, payload bytes and timestamps so the binary
// metadata/index can be exercised without runtime capture.
type PacketSpec struct {
	Session string
	Time    time.Time
	Payload []byte
	// Src/Dst/Flags override the default TCP endpoints/flags when set, so a test
	// can create distinct directional flows within a session.
	Src   string
	Dst   string
	Flags string
}

// SegmentRecords writes a finalized .fev segment of the given records into dir
// and returns its store Object and the manifest row for the archive store. It
// mirrors Segment/SegmentSessions but takes explicit records so a test controls
// every session/timestamp/payload. Records must be appended in capture order.
func SegmentRecords(t testing.TB, dir, machine, seedName string, recs []PacketSpec) (st.Object, f.Fields) {
	t.Helper()
	if e := os.MkdirAll(dir, 0750); e != nil {
		t.Fatal(e)
	}
	id := sha256.Sum256([]byte(fmt.Sprintf("synthetic-records:%s:%s", machine, seedName)))
	name := fmt.Sprintf("seg-%x.fev", id)
	h, e := os.Create(filepath.Join(dir, name))
	if e != nil {
		t.Fatal(e)
	}
	w, e := f.NewWriter(context.Background(), h, f.Header{LogicalID: id}, f.WriterOptions{}, st.Scratch(dir))
	if e != nil {
		t.Fatal(e)
	}
	distinct := map[string]bool{}
	for _, r := range recs {
		ts, e := f.FromTime(r.Time)
		if e != nil {
			t.Fatal(e)
		}
		sum := sha256.Sum256(r.Payload)
		src, dst, flags := r.Src, r.Dst, r.Flags
		if src == "" {
			src = "192.0.2.1:1234"
		}
		if dst == "" {
			dst = "198.51.100.2:443"
		}
		if flags == "" {
			flags = "SYN,ACK"
		}
		rec := Fields(t, map[uint32]any{
			1:  r.Session,
			2:  ts,
			3:  uint64(1), // TCP
			4:  f.Endpoint(src),
			5:  f.Endpoint(dst),
			6:  f.Flags("TCP", flags),
			10: uint64(1), // full payload
			11: uint64(len(r.Payload)),
			12: sum,
			13: r.Payload,
			14: f.Address("192.0.2.1"),
		})
		if e = w.Append(f.Record{Fields: rec}); e != nil {
			t.Fatal(e)
		}
		if r.Session != "" {
			distinct[r.Session] = true
		}
	}
	result, e := w.Finalize(f.Metadata{Machine: f.Value[string]{Present: true, Value: machine}, Dropped: f.Value[uint64]{Present: true, Value: 0}, Completeness: 1})
	if e != nil {
		t.Fatal(e)
	}
	h.Close()
	session := ""
	if len(distinct) == 1 {
		for s := range distinct {
			session = s
		}
	}
	o := st.Object{Kind: 1, Format: 2, ID: st.Hex(id), SHA256: st.Hex(result.SHA256), Bytes: result.Bytes, File: name}
	row := Fields(t, map[uint32]any{1: session, 2: name, 3: result.SHA256, 4: result.Bytes, 5: uint64(len(recs)), 6: uint64(0), 9: uint64(1), 10: uint64(2), 12: id, 13: uint64(2), 14: []uint64{1, 0}, 15: []uint64{1, 0}, 16: result.IndexSHA256, 22: uint64(1), 24: id, 253: uint64(0), 2048: "preserve raw entry"})
	return o, row
}
