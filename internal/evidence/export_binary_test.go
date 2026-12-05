package evidence

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/capture"
	f "github.com/mohammadali-al/fleet-control-monitoring-platform/internal/evidenceformat"
	st "github.com/mohammadali-al/fleet-control-monitoring-platform/internal/evidencestore"
	fx "github.com/mohammadali-al/fleet-control-monitoring-platform/internal/evidencestore/testfixture"
)

// archiveBinary files a finalized .fev segment into the archive's binary store.
func archiveBinary(t *testing.T, a *Archive, machine, name string, recs []fx.PacketSpec) {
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

// spyNoDecode installs a decode spy that fails the test if any packet record is
// decoded while it is active (restored on cleanup). It proves a code path reads
// only container metadata/index.
func spyNoDecode(t *testing.T) {
	t.Helper()
	prev := OnPacketRecordDecode
	OnPacketRecordDecode = func(machine, file string) {
		t.Errorf("packet record decoded on a metadata-only path: %s/%s", machine, file)
	}
	t.Cleanup(func() { OnPacketRecordDecode = prev })
}

func binaryFixture(t *testing.T) *Archive {
	t.Helper()
	a, err := OpenArchive(t.TempDir(), ArchiveOptions{DiskUsage: func(string) (float64, error) { return 1, nil }})
	if err != nil {
		t.Fatal(err)
	}
	// Shared segment: sess A 4 records, sess B 2 records, distinct flows per session.
	archiveBinary(t, a, "m1", "shared", []fx.PacketSpec{
		{Session: "A", Time: t0, Payload: []byte("alpha-0")},
		{Session: "A", Time: t0.Add(1 * time.Second), Payload: []byte("alpha-1")},
		{Session: "B", Time: t0.Add(2 * time.Second), Payload: []byte("beta-0")},
		{Session: "A", Time: t0.Add(3 * time.Second), Payload: []byte("alpha-2")},
		{Session: "B", Time: t0.Add(4 * time.Second), Payload: []byte("beta-1")},
		{Session: "A", Time: t0.Add(5 * time.Second), Payload: []byte("alpha-3")},
	})
	return a
}

func TestBinaryExportDecodesAndMatches(t *testing.T) {
	a := binaryFixture(t)
	var decoded atomic.Int64
	prev := OnPacketRecordDecode
	OnPacketRecordDecode = func(string, string) { decoded.Add(1) }
	defer func() { OnPacketRecordDecode = prev }()

	var jb bytes.Buffer
	n, err := ExportJSON(&jb, a, Selector{Machine: "m1", Session: "A"})
	if err != nil || n != 4 {
		t.Fatalf("export A: n=%d err=%v", n, err)
	}
	if decoded.Load() == 0 {
		t.Fatal("explicit export did not decode any packet records")
	}
	var got []struct {
		Machine string `json:"machine"`
		capture.Record
	}
	if err := json.Unmarshal(jb.Bytes(), &got); err != nil {
		t.Fatalf("json parse: %v\n%s", err, jb.String())
	}
	if len(got) != 4 {
		t.Fatalf("A records = %d, want 4", len(got))
	}
	for i, g := range got {
		if g.SessionID != "A" || g.Machine != "m1" || g.PayloadStatus != capture.PayloadFull {
			t.Errorf("record %d wrong: %+v", i, g)
		}
	}

	// CSV count for B.
	var cb bytes.Buffer
	if cn, err := ExportCSV(&cb, a, Selector{Machine: "m1", Session: "B"}); err != nil || cn != 2 {
		t.Fatalf("csv B: n=%d err=%v", cn, err)
	}
	rows, _ := csv.NewReader(&cb).ReadAll()
	if len(rows) != 3 { // header + 2
		t.Fatalf("csv B rows = %d, want 3", len(rows))
	}

	// PCAPNG whole archive = 6 packets.
	var pb bytes.Buffer
	if pn, err := ExportPCAPNG(&pb, a, Selector{}); err != nil || pn != 6 {
		t.Fatalf("pcapng all: n=%d err=%v", pn, err)
	}
}

func TestBinaryMetadataPathsNeverDecode(t *testing.T) {
	a := binaryFixture(t)
	spyNoDecode(t)

	statsA, err := a.SessionTotalsFor("m1", "A", time.Time{}, time.Time{})
	if err != nil || !statsA.Known || statsA.Records != 4 {
		t.Fatalf("A totals = %+v err=%v, want 4 known", statsA, err)
	}
	statsB, err := a.SessionTotalsFor("m1", "B", time.Time{}, time.Time{})
	if err != nil || !statsB.Known || statsB.Records != 2 {
		t.Fatalf("B totals = %+v err=%v, want 2 known", statsB, err)
	}
	seg := a.mustSegment(t, "m1")
	per, err := a.SessionSegmentStats("m1", seg)
	if err != nil {
		t.Fatal(err)
	}
	if per["A"].Records != 4 || per["B"].Records != 2 {
		t.Fatalf("per-session = %+v, want A=4 B=2", per)
	}
	flowsA, known, err := a.SessionFlows("m1", "A")
	if err != nil || !known || flowsA < 1 {
		t.Fatalf("A flows = %d known=%v err=%v", flowsA, known, err)
	}
}

// mustSegment returns the single archived segment of a machine (test helper).
func (a *Archive) mustSegment(t *testing.T, machine string) ArchivedSegment {
	t.Helper()
	segs, err := a.Segments(machine)
	if err != nil {
		t.Fatal(err)
	}
	if len(segs) != 1 {
		t.Fatalf("segments = %d, want 1", len(segs))
	}
	return segs[0]
}

func TestBinaryWindowQueryWholeSecondAndFine(t *testing.T) {
	a := binaryFixture(t)
	spyNoDecode(t)
	// Whole-second half-open window [t0, t0+3s): A has records at t0, +1s, +2s(B), +3s.
	// A in [t0, t0+3s) -> t0 and t0+1s = 2 records.
	whole, err := a.SessionTotalsFor("m1", "A", t0, t0.Add(3*time.Second))
	if err != nil || !whole.Known || whole.Records != 2 {
		t.Fatalf("A [t0,t0+3s) = %+v err=%v, want 2 known", whole, err)
	}
	// Sub-second window boundary the whole-second index cannot answer -> unknown,
	// never a guessed zero.
	fine, err := a.SessionTotalsFor("m1", "A", t0.Add(500*time.Millisecond), t0.Add(2500*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	if fine.Known {
		t.Fatalf("sub-second window should be unavailable, got %+v", fine)
	}
}
