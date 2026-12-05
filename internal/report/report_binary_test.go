package report

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/evidence"
	f "github.com/mohammadali-al/fleet-control-monitoring-platform/internal/evidenceformat"
	st "github.com/mohammadali-al/fleet-control-monitoring-platform/internal/evidencestore"
	fx "github.com/mohammadali-al/fleet-control-monitoring-platform/internal/evidencestore/testfixture"
)

func fileBinarySegment(t *testing.T, a *evidence.Archive, machine, name string, recs []fx.PacketSpec) {
	t.Helper()
	src := t.TempDir()
	o, row := fx.SegmentRecords(t, src, machine, name, recs)
	store, e := st.Open(filepath.Join(a.Root(), machine), machine, f.ArchiveManifest)
	if e != nil {
		t.Fatal(e)
	}
	part, e := store.Partial(o)
	if e != nil {
		t.Fatal(e)
	}
	b, e := os.ReadFile(filepath.Join(src, o.File))
	if e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(part, b, 0o640); e != nil {
		t.Fatal(e)
	}
	if e = store.CommitObject(context.Background(), o, part, row); e != nil {
		t.Fatal(e)
	}
}

// TestReportBinaryEvidenceExactCounts proves a report built from binary evidence
// reports exact packet/flow/payload counts from container metadata only, with no
// packet-record decode, and a decode spy enforces that invariant.
func TestReportBinaryEvidenceExactCounts(t *testing.T) {
	prev := evidence.OnPacketRecordDecode
	evidence.OnPacketRecordDecode = func(m, file string) { t.Errorf("packet decoded gathering report: %s/%s", m, file) }
	defer func() { evidence.OnPacketRecordDecode = prev }()

	a, err := evidence.OpenArchive(t.TempDir(), evidence.ArchiveOptions{DiskUsage: func(string) (float64, error) { return 1, nil }})
	if err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 3, 9, 10, 0, 5, 0, time.UTC)
	// 5 records of session S across two distinct flows (two destination ports).
	fileBinarySegment(t, a, "worker-1", "bin", []fx.PacketSpec{
		{Session: "S-bin", Time: base, Dst: "203.0.113.7:80", Payload: []byte("0123456789")}, // 10
		{Session: "S-bin", Time: base.Add(1 * time.Second), Dst: "203.0.113.7:80", Payload: []byte("0123456789")},
		{Session: "S-bin", Time: base.Add(2 * time.Second), Dst: "203.0.113.7:443", Payload: []byte("0123456789")},
		{Session: "S-bin", Time: base.Add(3 * time.Second), Dst: "203.0.113.7:443", Payload: []byte("0123456789")},
		{Session: "S-bin", Time: base.Add(4 * time.Second), Dst: "203.0.113.7:443", Payload: []byte("0123456789")},
	})

	spec := Spec{
		Project: "Acme", TestID: "T-bin",
		Target: Target{IP: "203.0.113.7"},
		Start:  base.Add(-time.Second), End: base.Add(time.Minute),
		Workers:  []Worker{{Machine: "worker-1"}},
		Commands: []Command{{SessionID: "S-bin", Machine: "worker-1", Command: "load", Start: base, End: base.Add(10 * time.Second)}},
		Now:      func() time.Time { return base.Add(time.Hour) },
	}
	d, err := Gather(spec, Sources{Archive: a})
	if err != nil {
		t.Fatalf("Gather: %v", err)
	}
	c := d.Commands[0]
	if !c.PacketsKnown || c.Packets != 5 {
		t.Errorf("packets = %d known=%v, want 5 known", c.Packets, c.PacketsKnown)
	}
	if !c.FlowsKnown || c.Flows != 2 {
		t.Errorf("flows = %d known=%v, want 2 known", c.Flows, c.FlowsKnown)
	}
	if !c.PayloadBytesKnown || c.PayloadBytes != 50 {
		t.Errorf("payload = %d known=%v, want 50 known", c.PayloadBytes, c.PayloadBytesKnown)
	}
	if !d.Totals.PacketsKnown || d.Totals.Packets != 5 || !d.Totals.FlowsKnown || d.Totals.Flows != 2 {
		t.Errorf("totals = %+v, want 5 packets / 2 flows known", d.Totals)
	}
	var buf bytes.Buffer
	if err := Render(&buf, d); err != nil {
		t.Fatalf("Render: %v", err)
	}
	if bytes.Contains(buf.Bytes(), []byte("unknown")) {
		t.Errorf("binary-evidence report should not show unknown counts")
	}
}
