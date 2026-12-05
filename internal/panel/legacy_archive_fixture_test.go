package panel

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/capture"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/evidence"
)

// declareLegacyFixture models an existing archive with explicit source metadata.
// Test construction knows these memberships; runtime receive must not scan
// packet bodies to manufacture them. Preview/report policy changes are T-0106.
func declareLegacyFixture(t *testing.T, a *evidence.Archive, machine, file string, recs []capture.Record) *evidence.Archive {
	t.Helper()
	path := filepath.Join(a.Root(), machine, evidence.ArchiveManifestName)
	b, e := os.ReadFile(path)
	if e != nil {
		t.Fatal(e)
	}
	var m evidence.ArchiveManifest
	if e = json.Unmarshal(b, &m); e != nil {
		t.Fatal(e)
	}
	var ids []string
	seen := map[string]bool{}
	for _, r := range recs {
		if !seen[r.SessionID] {
			ids = append(ids, r.SessionID)
			seen[r.SessionID] = true
		}
	}
	for i := range m.Segments {
		if m.Segments[i].File == file {
			m.Segments[i].Sessions = ids
			m.Segments[i].MembershipKnown = true
			m.Segments[i].CountsKnown = true
		}
	}
	b, e = json.Marshal(&m)
	if e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(path, b, 0640); e != nil {
		t.Fatal(e)
	}
	again, e := evidence.OpenArchive(filepath.Dir(a.Root()), evidence.ArchiveOptions{})
	if e != nil {
		t.Fatal(e)
	}
	return again
}
