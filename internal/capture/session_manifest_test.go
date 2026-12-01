package capture

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestManifestSessionSchemaBackCompat(t *testing.T) {
	dir := t.TempDir()
	legacy := `{"schema_version":1,"machine":"m1","segments":[{"file":"old.ndjson","sha256":"old","records":2,"schema_version":1}]}`
	if err := os.WriteFile(filepath.Join(dir, ManifestName), []byte(legacy), 0o640); err != nil {
		t.Fatal(err)
	}
	m, err := LoadManifest(dir, "m1")
	if err != nil {
		t.Fatal(err)
	}
	if m.SchemaVersion != 1 || len(m.Entries()) != 1 || m.Entries()[0].SessionID != "" {
		t.Fatalf("legacy manifest = %+v", m)
	}
	if err := m.Add(SegmentEntry{SessionID: "new", File: "new.ndjson", SchemaVersion: SchemaVersion}); err != nil {
		t.Fatal(err)
	}
	m, err = LoadManifest(dir, "m1")
	if err != nil {
		t.Fatal(err)
	}
	if m.SchemaVersion != SchemaVersion || SchemaVersion <= 1 || len(m.Entries()) != 2 ||
		m.Entries()[0].SessionID != "" || m.Entries()[0].SchemaVersion != 1 || m.Entries()[1].SessionID != "new" {
		t.Fatalf("upgraded manifest = %+v", m)
	}
}

func sessionManifestFixture(t *testing.T) (string, SessionManifest, []SegmentEntry) {
	t.Helper()
	w := newWriter(t, SegmentConfig{MaxBytes: 1})
	w.sessionID = "s1"
	ts := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	for _, payload := range []string{"first", "second"} {
		if err := w.Write(rec(t, "s1", ts, []byte(payload))); err != nil {
			t.Fatal(err)
		}
		w.AddDropped(3)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	entries := w.Manifest().Entries()
	// Unrelated and legacy entries need not even have locally present files.
	entries = []SegmentEntry{entries[0], {SessionID: "s2", File: "absent"}, {File: "legacy"}, entries[1]}
	m := buildSessionManifest("s1", SessionMeta{
		Command: "probe --target example.test", User: "operator", Host: "worker-1", Mode: "replica",
		ManeuverID: "mv-1", RunID: "run-1", ItemID: "item-1", Replica: 2, StartTime: ts,
	}, ts.Add(time.Second), entries)
	return w.dir, m, entries
}

func TestSessionManifestRoundTripAndRebuild(t *testing.T) {
	dir, want, entries := sessionManifestFixture(t)
	if err := WriteSessionManifest(dir, want); err != nil {
		t.Fatal(err)
	}
	got, err := LoadSessionManifest(dir, want.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("round trip = %+v, want %+v", got, want)
	}
	raw, err := os.ReadFile(filepath.Join(dir, sessionManifestName(want.SessionID)))
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"server_time", "clock_offset_ns", "agent_signature"} {
		if string(fields[name]) != "null" {
			t.Errorf("%s = %s, want explicit null", name, fields[name])
		}
	}
	if want.Records != 2 || want.Dropped != 6 || len(want.SegmentSHA256s) != 2 {
		t.Fatalf("session counts = %+v", want)
	}
	expectedRoot := sha256.Sum256([]byte(strings.Join(want.SegmentSHA256s, "")))
	if want.SessionRootSHA256 != hex.EncodeToString(expectedRoot[:]) {
		t.Fatal("root does not hash concatenated hex digests in capture order")
	}
	broken := want
	broken.Records, broken.Dropped = -1, 0
	broken.SegmentSHA256s, broken.SessionRootSHA256 = nil, "wrong"
	rebuilt, err := RebuildSessionManifest(dir, broken, entries)
	if err != nil || !reflect.DeepEqual(rebuilt, want) {
		t.Fatalf("rebuild = %+v, err=%v, want %+v", rebuilt, err, want)
	}
	if err := ReconcileSessionManifest(dir, got, entries); err != nil {
		t.Fatal(err)
	}
	// Retained metadata stays loadable even when raw evidence is unavailable.
	if err := os.Remove(filepath.Join(dir, entries[0].File)); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadSessionManifest(dir, want.SessionID); err != nil {
		t.Fatal(err)
	}
}

func TestSessionManifestReconciliationRejectsChanges(t *testing.T) {
	for _, kind := range []string{"root", "counts", "hashes", "order", "omitted", "missing", "resized", "tampered"} {
		t.Run(kind, func(t *testing.T) {
			dir, m, entries := sessionManifestFixture(t)
			switch kind {
			case "root":
				m.SessionRootSHA256 = "wrong"
			case "counts":
				m.Dropped++
			case "hashes":
				m.SegmentSHA256s[0] = "wrong"
			case "order":
				entries[0], entries[3] = entries[3], entries[0]
			case "omitted":
				entries = entries[1:]
			case "missing":
				if err := os.Remove(filepath.Join(dir, entries[0].File)); err != nil {
					t.Fatal(err)
				}
			case "resized", "tampered":
				path := filepath.Join(dir, entries[0].File)
				raw, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if kind == "resized" {
					raw = append(raw, 'x')
				} else {
					raw[0] ^= 1 // same length, changed bytes
				}
				if err := os.WriteFile(path, raw, 0o640); err != nil {
					t.Fatal(err)
				}
			}
			if err := ReconcileSessionManifest(dir, m, entries); err == nil {
				t.Fatal("reconciliation accepted changed session evidence")
			}
		})
	}
}

func TestCaptureSessionManifestsIsolateSessions(t *testing.T) {
	c, err := NewController(Config{DataDir: t.TempDir(), Machine: "m1", Segment: SegmentConfig{MaxBytes: 1}})
	if err != nil {
		t.Fatal(err)
	}
	ts := time.Now().UTC()
	c.resolver = &SourceIPResolver{route: func(net.IP) (net.IP, error) { return net.ParseIP("10.0.0.2"), nil }}
	pkt := udpv4(t, "10.0.0.2", "10.0.0.3", 1234, 53, []byte("fixture"))
	c.newSource = func(cg string, _ int, _ *slog.Logger) (packetSource, error) {
		count := 2
		if cg == "b" {
			count = 3
		}
		pkts := make([]capturedPacket, count)
		for i := range pkts {
			pkts[i] = capturedPacket{data: pkt, ts: ts}
		}
		return newFakeSource(pkts, 5), nil
	}
	a, err := c.CaptureWithMeta("a", "a", SessionMeta{Command: "probe a", User: "op", Host: "m1", Mode: "oneshot", StartTime: ts})
	if err != nil {
		t.Fatal(err)
	}
	b, err := c.CaptureWithMeta("b", "b", SessionMeta{Mode: "pty", StartTime: ts})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = a.Stop(); _, _ = b.Stop() })
	// Stop concurrently; each writer sees the shared machine manifest.
	var wg sync.WaitGroup
	for _, sc := range []*SessionCapture{a, b} {
		wg.Add(1)
		go func(sc *SessionCapture) {
			defer wg.Done()
			if _, err := sc.Stop(); err != nil {
				t.Errorf("Stop %s: %v", sc.SessionID, err)
			}
		}(sc)
	}
	wg.Wait()
	index, err := LoadManifest(c.machineDir(), "m1")
	if err != nil {
		t.Fatal(err)
	}
	if len(index.Entries()) != 5 {
		t.Fatalf("machine segments = %d, want 5", len(index.Entries()))
	}
	for id, count := range map[string]int{"a": 2, "b": 3} {
		m, err := LoadSessionManifest(c.machineDir(), id)
		if err != nil {
			t.Fatal(err)
		}
		if m.Records != count || m.Dropped != 5 || len(m.SegmentSHA256s) != count ||
			!m.AgentStartTime.Equal(ts) || m.AgentEndTime.Before(ts) || m.AgentEndTime.After(time.Now()) {
			t.Fatalf("session %s = %+v", id, m)
		}
		if id == "a" && (m.Command != "probe a" || m.User != "op" || m.Host != "m1" || m.Mode != "oneshot") {
			t.Fatalf("normal command metadata = %+v", m)
		}
		if id == "b" && (m.Command != "" || m.Mode != "pty") {
			t.Fatalf("empty PTY command metadata = %+v", m)
		}
		if err := ReconcileSessionManifest(c.machineDir(), m, index.Entries()); err != nil {
			t.Fatal(err)
		}
	}
	before, err := LoadSessionManifest(c.machineDir(), "a")
	if err != nil {
		t.Fatal(err)
	}
	sum, err := a.Stop()
	if err != nil || sum.Segments != 2 {
		t.Fatalf("repeated Stop = %+v, %v", sum, err)
	}
	after, err := LoadSessionManifest(c.machineDir(), "a")
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatalf("repeated Stop changed durable record: %+v, %v", after, err)
	}
}

func TestEmptyCaptureStillWritesSessionManifest(t *testing.T) {
	c, err := NewController(Config{DataDir: t.TempDir(), Machine: "m1"})
	if err != nil {
		t.Fatal(err)
	}
	c.newSource = func(string, int, *slog.Logger) (packetSource, error) { return newFakeSource(nil, 0), nil }
	before := time.Now()
	sc, err := c.Capture("empty", "fixture")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sc.Stop(); err != nil {
		t.Fatal(err)
	}
	m, err := LoadSessionManifest(c.machineDir(), "empty")
	if err != nil {
		t.Fatal(err)
	}
	emptyHash := sha256.Sum256(nil)
	if m.Command != "" || m.Records != 0 || m.Dropped != 0 || m.SegmentSHA256s == nil || len(m.SegmentSHA256s) != 0 ||
		m.SessionRootSHA256 != hex.EncodeToString(emptyHash[:]) || m.AgentStartTime.Before(before) {
		t.Fatalf("empty session = %+v", m)
	}
	if err := ReconcileSessionManifest(c.machineDir(), m, nil); err != nil {
		t.Fatal(err)
	}
}

func TestCaptureReturnsSessionManifestWriteFailure(t *testing.T) {
	c, err := NewController(Config{DataDir: t.TempDir(), Machine: "m1"})
	if err != nil {
		t.Fatal(err)
	}
	c.newSource = func(string, int, *slog.Logger) (packetSource, error) { return newFakeSource(nil, 0), nil }
	sc, err := c.Capture("fixture", "fixture")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = sc.Stop() })
	// A directory at the destination prevents the atomic rename from succeeding.
	if err := os.Mkdir(filepath.Join(c.machineDir(), sessionManifestName("fixture")), 0o750); err != nil {
		t.Fatal(err)
	}
	_, firstErr := sc.Stop()
	if firstErr == nil || !strings.Contains(firstErr.Error(), "replace session manifest") {
		t.Fatalf("Stop error = %v, want persistence failure", firstErr)
	}
	if _, err := sc.Stop(); err != firstErr {
		t.Fatalf("repeated Stop lost persistence error: %v", err)
	}
	temps, err := filepath.Glob(filepath.Join(c.machineDir(), ".session-*.tmp"))
	if err != nil || len(temps) != 0 {
		t.Fatalf("temporary session files left after failure: %v, %v", temps, err)
	}
}
