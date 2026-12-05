package evidence

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/gopacket/pcapgo"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/capture"
)

func TestExportCommandKnownMissingEmptyAndMachineScoped(t *testing.T) {
	a, _ := exportFixture(t)
	command := "fixture --label \"comma, newline\n\" --target 192.0.2.1"
	for _, v := range []struct{ machine, id, command string }{{"m1", "S1", command}, {"m1", "S2", ""}, {"m2", "S1", "other machine"}} {
		m := sessionRecord(t, t.TempDir(), v.id, v.command, nil)
		if err := a.StoreSessionManifest(v.machine, m); err != nil {
			t.Fatal(err)
		}
	}
	var jb, cb bytes.Buffer
	if n, err := ExportJSON(&jb, a, Selector{}); err != nil || n != 12 {
		t.Fatalf("JSON: %d %v", n, err)
	}
	var rows []map[string]json.RawMessage
	if err := json.Unmarshal(jb.Bytes(), &rows); err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		var id string
		_ = json.Unmarshal(row["session_id"], &id)
		b, ok := row["command"]
		if !ok {
			t.Fatal("command field omitted")
		}
		if id == "S3" {
			if string(b) != "null" {
				t.Fatalf("missing command: %s", b)
			}
			continue
		}
		var got string
		if err := json.Unmarshal(b, &got); err != nil {
			t.Fatal(err)
		}
		want := ""
		if id == "S1" {
			want = command
		}
		if got != want {
			t.Fatalf("%s command %q != %q", id, got, want)
		}
	}
	if _, err := ExportCSV(&cb, a, Selector{}); err != nil {
		t.Fatal(err)
	}
	crows, err := csv.NewReader(&cb).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if len(crows[0]) != 16 || crows[0][15] != "command" || crows[0][14] != "src_ip_used" {
		t.Fatalf("CSV incompatible columns: %v", crows[0])
	}
	for _, row := range crows[1:] {
		want := ""
		if row[1] == "S1" {
			want = command
		}
		if row[15] != want {
			t.Fatalf("CSV command %q != %q", row[15], want)
		}
	}
}

func TestExportCommandCacheBoundsAndNegativeLookup(t *testing.T) {
	a, _ := exportFixture(t)
	c := newCommandCache(a)
	loads := 0
	c.load = func(machine, id string) (capture.SessionManifest, error) {
		loads++
		if id == "absent" {
			return capture.SessionManifest{}, os.ErrNotExist
		}
		return capture.SessionManifest{Command: machine + id}, nil
	}
	for i := 0; i < 10000; i++ {
		if got, err := c.get("m1", "S"); err != nil || got == nil || *got != "m1S" {
			t.Fatalf("lookup: %v %v", got, err)
		}
		if got, err := c.get("m1", "absent"); err != nil || got != nil {
			t.Fatalf("negative: %v %v", got, err)
		}
	}
	if loads != 2 {
		t.Fatalf("per-packet metadata reads: %d", loads)
	}
	if got, err := c.get("m2", "S"); err != nil || got == nil || *got != "m2S" {
		t.Fatal("cache crossed machine boundary")
	}
	for i := 0; i < 2*maxExportCacheEntries; i++ {
		if _, err := c.get("m1", fmt.Sprint(i)); err != nil {
			t.Fatal(err)
		}
	}
	if len(c.entries) > maxExportCacheEntries {
		t.Fatal("unbounded cache entries")
	}
	c.load = func(machine, id string) (capture.SessionManifest, error) {
		return capture.SessionManifest{Command: strings.Repeat("x", MaxSessionManifestBytes-1024)}, nil
	}
	for i := 0; i < 100; i++ {
		if _, err := c.get("m1", fmt.Sprintf("large-%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	if c.bytes > maxExportCacheBytes {
		t.Fatal("unbounded cache string bytes")
	}
}

func pcapComment(t *testing.T, b []byte) map[string]json.RawMessage {
	t.Helper()
	r, err := pcapgo.NewNgReader(bytes.NewReader(b), pcapgo.DefaultNgReaderOptions)
	if err != nil {
		t.Fatal(err)
	}
	var comment map[string]json.RawMessage
	if err := json.Unmarshal([]byte(r.SectionInfo().Comment), &comment); err != nil {
		t.Fatal(err)
	}
	return comment
}

func TestPCAPNGSessionCommentIncludesZeroPacketAndKnownCommands(t *testing.T) {
	a, _ := exportFixture(t)
	for _, id := range []string{"S1", "zero"} {
		m := sessionRecord(t, t.TempDir(), id, "fixture --target 192.0.2.1", nil)
		if err := a.StoreSessionManifest("m1", m); err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		n, err := ExportPCAPNG(&out, a, Selector{Machine: "m1", Session: id})
		if err != nil || (id == "zero" && n != 0) {
			t.Fatalf("pcap: %d %v", n, err)
		}
		comment := pcapComment(t, out.Bytes())
		var gotID string
		_ = json.Unmarshal(comment["session_id"], &gotID)
		var sessions []pcapSession
		_ = json.Unmarshal(comment["sessions"], &sessions)
		if gotID != id || len(sessions) != 1 || sessions[0].SessionID != id || sessions[0].Command == nil || *sessions[0].Command != m.Command {
			t.Fatalf("SHB: %s", comment)
		}
	}
	var out bytes.Buffer
	if _, err := ExportPCAPNG(&out, a, Selector{}); err != nil {
		t.Fatal(err)
	}
	comment := pcapComment(t, out.Bytes())
	if string(comment["membership_complete"]) != "false" {
		t.Fatal("legacy membership falsely complete")
	}
}

func TestPCAPNGCommentBoundsBeforeWritingPackets(t *testing.T) {
	a, _ := exportFixture(t)
	// Large command is omitted, while explicit zero-packet identity survives.
	m := sessionRecord(t, t.TempDir(), "zero", strings.Repeat("x", maxSectionCommentBytes+1), nil)
	if err := a.StoreSessionManifest("m1", m); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if n, err := ExportPCAPNG(&out, a, Selector{Machine: "m1", Session: "zero"}); err != nil || n != 0 {
		t.Fatalf("large command: %d %v", n, err)
	}
	comment := pcapComment(t, out.Bytes())
	if string(comment["commands_omitted"]) != "true" || !bytes.Contains(comment["sessions"], []byte(`"session_id":"zero"`)) {
		t.Fatalf("lost session id: %s", comment)
	}
	// Deliberately unavailable objects prove preflight fails before opening or
	// writing any packet. Session membership alone exceeds the pcapng option cap.
	mf, err := a.manifest("overflow")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 20; i++ {
		id := fmt.Sprintf("%04d-", i) + strings.Repeat("x", MaxSessionIDBytes-5)
		if err := mf.put(ArchivedSegment{SegmentEntry: capture.SegmentEntry{SessionID: id, File: fmt.Sprint(i)}, Session: id, Sessions: []string{id}}); err != nil {
			t.Fatal(err)
		}
	}
	out.Reset()
	if n, err := ExportPCAPNG(&out, a, Selector{Machine: "overflow"}); err == nil || !strings.Contains(err.Error(), "comment limit") || n != 0 || out.Len() != 0 {
		t.Fatalf("overflow: n=%d bytes=%d err=%v", n, out.Len(), err)
	}
}

func TestSessionReconcileRejectsUnknownAndUnsafeIndexedPaths(t *testing.T) {
	a, _ := exportFixture(t)
	if err := a.ReconcileSession("m1", "S1"); err == nil {
		t.Fatal("unknown provenance verified")
	}
	// Legacy packet memberships do not supply the authoritative SessionID
	// provenance; even an otherwise valid zero record cannot prove completeness.
	legacyZero := sessionRecord(t, t.TempDir(), "S1", "fixture", nil)
	if err := a.StoreSessionManifest("m1", legacyZero); err != nil {
		t.Fatal(err)
	}
	if err := a.ReconcileSession("m1", "S1"); !errors.Is(err, ErrSessionIncomplete) {
		t.Fatalf("legacy provenance incorrectly verified: %v", err)
	}
	dir := t.TempDir()
	e := sessionSegment(t, dir, "a.ndjson", "S", t0)
	m := sessionRecord(t, dir, "S", "fixture", []capture.SegmentEntry{e})
	if err := a.StoreSessionManifest("m3", m); err != nil {
		t.Fatal(err)
	}
	mf, err := a.manifest("m3")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"../outside", filepath.Join("S", "..", "a.ndjson")} {
		if err := mf.put(ArchivedSegment{SegmentEntry: e, Session: "S", Sessions: []string{"S"}, Path: path}); err != nil {
			t.Fatal(err)
		}
		if err := a.ReconcileSession("m3", "S"); err == nil || !strings.Contains(err.Error(), "unsafe") {
			t.Fatalf("indexed path accepted: %v", err)
		}
	}
}
