package panel

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/evidence"
	f "github.com/mohammadali-al/fleet-control-monitoring-platform/internal/evidenceformat"
	st "github.com/mohammadali-al/fleet-control-monitoring-platform/internal/evidencestore"
	fx "github.com/mohammadali-al/fleet-control-monitoring-platform/internal/evidencestore/testfixture"
)

// archiveBinarySegment files a synthetic finalized .fev segment directly into
// the archive's binary store for machine, so metadata-only panel paths can be
// exercised against real binary metadata (exact per-session counts, flow unions
// and whole-second time bins) with no runtime capture. It is the binary
// counterpart of archiveRecords (legacy NDJSON).
func archiveBinarySegment(t *testing.T, arch *evidence.Archive, machine, name string, recs []fx.PacketSpec) {
	t.Helper()
	src := t.TempDir()
	o, row := fx.SegmentRecords(t, src, machine, name, recs)
	store, e := st.Open(filepath.Join(arch.Root(), machine), machine, f.ArchiveManifest)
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
