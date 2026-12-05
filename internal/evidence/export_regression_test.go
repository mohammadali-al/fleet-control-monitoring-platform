package evidence

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/capture"
	f "github.com/mohammadali-al/fleet-control-monitoring-platform/internal/evidenceformat"
	st "github.com/mohammadali-al/fleet-control-monitoring-platform/internal/evidencestore"
	fx "github.com/mohammadali-al/fleet-control-monitoring-platform/internal/evidencestore/testfixture"
)

// TestLegacySessionExportIncludesUnknownMembership is the brief's regression:
// an explicit session export must consider legacy segments whose membership is
// unknown as candidates and filter their decoded records, never silently omit a
// legacy segment that could contain matching packets.
func TestLegacySessionExportIncludesUnknownMembership(t *testing.T) {
	a, err := OpenArchive(t.TempDir(), ArchiveOptions{DiskUsage: func(string) (float64, error) { return 1, nil }})
	if err != nil {
		t.Fatal(err)
	}
	// A legacy NDJSON segment mixing sessions S and T -> committed with empty
	// SessionID, so its membership is unknown (_unattributed, MembershipKnown
	// false): the session prefilter must not skip it.
	mixed := []capture.Record{
		synthRecord(t, "S", t0, 0, 100),
		synthRecord(t, "T", t0.Add(time.Second), 1, 100),
		synthRecord(t, "S", t0.Add(2*time.Second), 2, 100),
	}
	archiveSegment(t, a, "m1", "seg-mixed.ndjson", mixed)

	seg := a.mustSegment(t, "m1")
	if seg.MembershipKnown {
		t.Fatalf("test needs an unknown-membership legacy segment, got %+v", seg)
	}

	var jb bytes.Buffer
	n, err := ExportJSON(&jb, a, Selector{Session: "S"})
	if err != nil {
		t.Fatalf("export S: %v", err)
	}
	if n != 2 {
		t.Fatalf("session export decoded+filtered %d records, want 2 (legacy unknown-membership segment must be a candidate)", n)
	}
}

// TestSessionExportSkipsNonMatchingBinarySegment proves the prefilter still
// trusts finalized binary membership: a session export does not decode a binary
// segment known not to hold the session.
func TestSessionExportSkipsNonMatchingBinarySegment(t *testing.T) {
	a := binaryFixture(t) // segment holds sessions A and B only
	var decoded int
	prev := OnPacketRecordDecode
	OnPacketRecordDecode = func(string, string) { decoded++ }
	defer func() { OnPacketRecordDecode = prev }()
	var jb bytes.Buffer
	n, err := ExportJSON(&jb, a, Selector{Session: "nope"})
	if err != nil || n != 0 {
		t.Fatalf("export nope: n=%d err=%v", n, err)
	}
	if decoded != 0 {
		t.Errorf("a binary segment known not to hold the session was decoded %d times", decoded)
	}
}

// commitPoisonedBinary files a finalized binary segment whose first packet frame
// is undecodable but whose framing/index/footer hashes stay valid.
func commitPoisonedBinary(t *testing.T, a *Archive, machine string) {
	t.Helper()
	src := t.TempDir()
	o, row := fx.Segment(t, src, machine, "S", 1, []byte("synthetic payload bytes for poison"))
	o, row = fx.PoisonPacket(t, src, o, row)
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

// TestCorruptBinaryExportFailsExplicitly proves a corrupt container makes the
// export fail with an error, never a silent success with zero records.
func TestCorruptBinaryExportFailsExplicitly(t *testing.T) {
	a, err := OpenArchive(t.TempDir(), ArchiveOptions{DiskUsage: func(string) (float64, error) { return 1, nil }})
	if err != nil {
		t.Fatal(err)
	}
	commitPoisonedBinary(t, a, "m1")
	var jb bytes.Buffer
	n, err := ExportJSON(&jb, a, Selector{Machine: "m1"})
	if err == nil {
		t.Fatalf("corrupt container exported %d records as success; want an explicit error", n)
	}
}

// TestExportLeavesNoScratch proves a completed export leaves no decoded cache or
// temp index behind: no fleet-export scratch dir survives the call.
func TestExportLeavesNoScratch(t *testing.T) {
	a := binaryFixture(t)
	before, _ := filepath.Glob(filepath.Join(os.TempDir(), "fleet-export-*"))
	var jb bytes.Buffer
	if _, err := ExportJSON(&jb, a, Selector{Machine: "m1"}); err != nil {
		t.Fatal(err)
	}
	after, _ := filepath.Glob(filepath.Join(os.TempDir(), "fleet-export-*"))
	if len(after) > len(before) {
		t.Errorf("export left scratch dirs behind: before=%d after=%d", len(before), len(after))
	}
}
