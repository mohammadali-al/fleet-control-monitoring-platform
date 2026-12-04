package evidence

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/capture"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/channel"
)

type senderFunc func(context.Context, channel.Envelope) error

func (f senderFunc) Send(ctx context.Context, e channel.Envelope) error { return f(ctx, e) }

func sessionSegment(t *testing.T, dir, name, id string, ts time.Time) capture.SegmentEntry {
	t.Helper()
	e := synthSegment(t, dir, testAgent, name, id, ts, 3, 10)
	e.SessionID = id
	m, err := capture.LoadManifest(dir, testAgent)
	if err != nil {
		t.Fatal(err)
	}
	entries := m.Entries()
	entries[len(entries)-1] = e
	rewriteManifest(t, dir, testAgent, entries)
	return e
}

func sessionRecord(t *testing.T, dir, id, command string, entries []capture.SegmentEntry) capture.SessionManifest {
	t.Helper()
	offset := int64(9007199254740993)
	m := capture.SessionManifest{SchemaVersion: 1, SessionID: id, Command: command,
		ManeuverID: "fixture-maneuver", RunID: "fixture-run", ItemID: "fixture-item", Replica: 2,
		User: "fixture-user", Host: "descriptive-host", Mode: "oneshot", AgentStartTime: t0.Add(123456789), AgentEndTime: t0.Add(time.Hour + 987654321), ClockOffsetNS: &offset}
	m, err := capture.RebuildSessionManifest(dir, m, entries)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func persistSession(t *testing.T, dir string, m capture.SessionManifest) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := capture.WriteSessionManifest(dir, m); err != nil {
		t.Fatal(err)
	}
}

func TestSessionPullMTLSOrderedMetadataAndZeroPacketReplay(t *testing.T) {
	r := newRig(t)
	// Capture order is deliberately the opposite of chronological archive order.
	e1 := sessionSegment(t, r.evDir, "first.ndjson", "session-A", t0.Add(time.Minute))
	e2 := sessionSegment(t, r.evDir, "second.ndjson", "session-A", t0)
	m := sessionRecord(t, r.evDir, "session-A", "fixture --target 192.0.2.1 --label \"a,b\"", []capture.SegmentEntry{e1, e2})
	empty := sessionRecord(t, r.evDir, "zero", "", nil)
	persistSession(t, r.evDir, m)
	persistSession(t, r.evDir, empty)
	ag := r.startAgent("127.0.0.1:0", agentOpts{})
	res := r.mustPull()
	if len(res.Fetched) != 2 {
		t.Fatalf("pull: %+v", res)
	}
	for _, want := range []capture.SessionManifest{m, empty} {
		got, err := r.archive.SessionManifest(testAgent, want.SessionID)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("metadata: %+v %v; want %+v", got, err, want)
		}
		if err := r.archive.ReconcileSession(testAgent, want.SessionID); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(r.archive.Root(), testAgent, capture.SessionManifestFilename(m.SessionID))
	before := mustRead(t, path)
	chunks := ag.sender.count(channel.TypeEvChunk)
	res = r.mustPull()
	if res.Bytes != 0 || ag.sender.count(channel.TypeEvChunk) != chunks || res.Skipped != 2 || !bytes.Equal(before, mustRead(t, path)) {
		t.Fatalf("replay changed bytes: %+v", res)
	}
	// Metadata arrives after every packet has already been acknowledged.
	late := sessionRecord(t, r.evDir, "late-zero", "fixture late-finalization", nil)
	persistSession(t, r.evDir, late)
	res = r.mustPull()
	if res.Bytes != 0 {
		t.Fatal("metadata-only update fetched packets")
	}
	if got, err := r.archive.SessionManifest(testAgent, late.SessionID); err != nil || got.Command != late.Command {
		t.Fatalf("late metadata: %+v %v", got, err)
	}
	// Reopen, then remove raw bytes: Tier-0 remains readable and incomplete.
	again, err := OpenArchive(filepath.Dir(r.archive.Root()), ArchiveOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(again.Root(), testAgent, "session-A", e1.File)); err != nil {
		t.Fatal(err)
	}
	if err := again.ReconcileSession(testAgent, m.SessionID); !errors.Is(err, ErrSessionIncomplete) {
		t.Fatalf("pruned: %v", err)
	}
	if got, err := again.SessionManifest(testAgent, m.SessionID); err != nil || got.Command != m.Command {
		t.Fatalf("retained metadata: %+v %v", got, err)
	}
}

func TestSessionArchiveConflictPrecisionAndReconciliation(t *testing.T) {
	r := newRig(t)
	e := sessionSegment(t, r.evDir, "a.ndjson", "S", t0)
	m := sessionRecord(t, r.evDir, "S", "fixture command", []capture.SegmentEntry{e})
	// uint64 values beyond float64 exact precision must survive storage/replay.
	m.Dropped = 9007199254740993
	if err := r.archive.StoreSessionManifest(testAgent, m); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(r.archive.Root(), testAgent, capture.SessionManifestFilename(m.SessionID))
	before := mustRead(t, p)
	if err := r.archive.StoreSessionManifest(testAgent, m); err != nil {
		t.Fatal(err)
	}
	got, err := r.archive.SessionManifest(testAgent, m.SessionID)
	if err != nil || got.Dropped != m.Dropped || got.ClockOffsetNS == nil || *got.ClockOffsetNS != *m.ClockOffsetNS || !got.AgentEndTime.Equal(m.AgentEndTime) {
		t.Fatalf("precision lost: %+v %v", got, err)
	}
	for _, change := range []func(*capture.SessionManifest){
		func(m *capture.SessionManifest) { m.Command = "conflicting" },
		func(m *capture.SessionManifest) { m.AgentEndTime = m.AgentEndTime.Add(time.Nanosecond) },
		func(m *capture.SessionManifest) { m.SessionRootSHA256 = strings.Repeat("0", 64) },
	} {
		changed := m
		change(&changed)
		if err := r.archive.StoreSessionManifest(testAgent, changed); err == nil {
			t.Fatal("accepted conflict")
		}
		if !bytes.Equal(before, mustRead(t, p)) {
			t.Fatal("conflict overwrote original")
		}
	}
	if err := r.archive.ReconcileSession(testAgent, m.SessionID); !errors.Is(err, ErrSessionIncomplete) {
		t.Fatalf("partial provenance: %v", err)
	}
	part, _ := r.archive.partialPath(testAgent, e)
	if err := os.MkdirAll(filepath.Dir(part), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(part, mustRead(t, filepath.Join(r.evDir, e.File)), 0o640); err != nil {
		t.Fatal(err)
	}
	if _, err := r.archive.Commit(testAgent, e, part); err != nil {
		t.Fatal(err)
	}
	if err := r.archive.ReconcileSession(testAgent, m.SessionID); err == nil || errors.Is(err, ErrSessionIncomplete) {
		t.Fatalf("counts mismatch: %v", err)
	}
	// Repair the synthetic index counts to the retained original, then verify.
	mf, _ := r.archive.manifest(testAgent)
	s := mf.snapshot()[0]
	s.Dropped = m.Dropped
	if err := mf.put(s); err != nil {
		t.Fatal(err)
	}
	if err := r.archive.ReconcileSession(testAgent, m.SessionID); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(r.archive.Root(), testAgent, s.Path)
	b := mustRead(t, path)
	b[0] ^= 1
	if err := os.WriteFile(path, b, 0o640); err != nil {
		t.Fatal(err)
	}
	if err := r.archive.ReconcileSession(testAgent, m.SessionID); err == nil || errors.Is(err, ErrSessionIncomplete) {
		t.Fatalf("bytes mismatch: %v", err)
	}
}

func TestSessionManifestOldPeersAndBounds(t *testing.T) {
	m := sessionRecord(t, t.TempDir(), "zero", "fixture", nil)
	b, _ := json.Marshal(ManifestMsg{Machine: testAgent, Sessions: []capture.SessionManifest{m}})
	got, err := decodeManifest(b)
	if err != nil || len(got.Sessions) != 1 || got.Sessions[0].Command != m.Command {
		t.Fatalf("roundtrip: %+v %v", got, err)
	}
	var old struct {
		Machine  string                 `json:"machine"`
		Segments []capture.SegmentEntry `json:"segments"`
	}
	if err := json.Unmarshal(b, &old); err != nil || old.Machine != testAgent {
		t.Fatalf("old server: %v", err)
	}
	for _, body := range []string{`{"machine":"agent-01","segments":[]}`, `{"machine":"agent-01","sessions":null}`} {
		if got, err := decodeManifest([]byte(body)); err != nil || len(got.Sessions) != 0 {
			t.Fatalf("old agent: %+v %v", got, err)
		}
	}
	for name, body := range map[string][]byte{
		"body":   bytes.Repeat([]byte(" "), MaxManifestBytes+1),
		"record": []byte(`{"machine":"agent-01","sessions":[` + string(bytes.Repeat([]byte(" "), MaxSessionManifestBytes)) + `{}]}`),
		"error":  []byte(`{"machine":"agent-01","error":"oversized offer"}`),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := decodeManifest(body); err == nil {
				t.Fatal("accepted invalid offer")
			}
		})
	}
	for name, change := range map[string]func(*capture.SessionManifest){
		"schema":   func(m *capture.SessionManifest) { m.SchemaVersion = 99 },
		"id":       func(m *capture.SessionManifest) { m.SessionID = strings.Repeat("x", MaxSessionIDBytes+1) },
		"command":  func(m *capture.SessionManifest) { m.Command = strings.Repeat("x", MaxSessionManifestBytes) },
		"hashes":   func(m *capture.SessionManifest) { m.SegmentSHA256s = make([]string, MaxSessionHashes+1) },
		"negative": func(m *capture.SessionManifest) { m.Records = -1 },
		"root":     func(m *capture.SessionManifest) { m.SessionRootSHA256 = strings.Repeat("0", 64) },
	} {
		t.Run(name, func(t *testing.T) {
			bad := m
			change(&bad)
			b, _ := json.Marshal(ManifestMsg{Machine: testAgent, Sessions: []capture.SessionManifest{bad}})
			if _, err := decodeManifest(b); err == nil {
				t.Fatal("accepted invalid metadata")
			}
		})
	}
	for _, count := range []int{2, MaxSessionManifests + 1} {
		repeated := make([]capture.SessionManifest, count)
		for i := range repeated {
			repeated[i] = m
			if count > 2 {
				repeated[i].SessionID = fmt.Sprintf("zero-%d", i)
			}
		}
		b, _ := json.Marshal(ManifestMsg{Machine: testAgent, Sessions: repeated})
		if _, err := decodeManifest(b); err == nil {
			t.Fatalf("accepted duplicate/oversized count %d", count)
		}
	}
}

func TestSessionJSONRequiresKnownCommandAndCounts(t *testing.T) {
	dir := t.TempDir()
	m := sessionRecord(t, dir, "zero", "", nil)
	b, _ := json.Marshal(m)
	var original map[string]json.RawMessage
	if err := json.Unmarshal(b, &original); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"command", "records", "dropped"} {
		for _, value := range []string{"missing", "null", "wrong-type"} {
			t.Run(field+"-"+value, func(t *testing.T) {
				bad := make(map[string]json.RawMessage, len(original))
				for k, v := range original {
					bad[k] = v
				}
				switch value {
				case "missing":
					delete(bad, field)
				case "null":
					bad[field] = json.RawMessage("null")
				case "wrong-type":
					if field == "command" {
						bad[field] = json.RawMessage("7")
					} else {
						bad[field] = json.RawMessage(`"0"`)
					}
				}
				raw, _ := json.Marshal(bad)
				offer, _ := json.Marshal(map[string]any{"machine": testAgent, "sessions": []json.RawMessage{raw}})
				if _, err := decodeManifest(offer); err == nil {
					t.Fatal("accepted malformed wire metadata")
				}
				path := filepath.Join(dir, capture.SessionManifestFilename(m.SessionID))
				if err := os.WriteFile(path, raw, 0o640); err != nil {
					t.Fatal(err)
				}
				if _, err := readSessionFile(path); err == nil {
					t.Fatal("accepted malformed local metadata")
				}
			})
		}
	}
	// An explicit known-empty command and zero counts remain valid, with
	// unset server_time/agent_signature allowed by the T-0100 schema.
	path := filepath.Join(dir, capture.SessionManifestFilename(m.SessionID))
	if err := os.WriteFile(path, b, 0o640); err != nil {
		t.Fatal(err)
	}
	got, err := readSessionFile(path)
	if err != nil || got.Command != "" || got.Records != 0 || got.Dropped != 0 {
		t.Fatalf("valid zero/empty rejected: %+v %v", got, err)
	}
	offer, _ := json.Marshal(ManifestMsg{Machine: testAgent, Sessions: []capture.SessionManifest{m}})
	if got, err := decodeManifest(offer); err != nil || len(got.Sessions) != 1 || got.Sessions[0].Command != "" {
		t.Fatalf("valid empty wire command: %+v %v", got, err)
	}
}

func TestSessionMetadataLocalBoundsAndErrorReply(t *testing.T) {
	dir := t.TempDir()
	m := sessionRecord(t, dir, "zero", "fixture", nil)
	path := filepath.Join(dir, capture.SessionManifestFilename(m.SessionID))
	if err := os.WriteFile(path, bytes.Repeat([]byte(" "), MaxSessionManifestBytes+1), 0o640); err != nil {
		t.Fatal(err)
	}
	replies := make(chan channel.Envelope, 4)
	ag, err := NewAgent(AgentConfig{Machine: testAgent, Dir: dir, Sender: senderFunc(func(_ context.Context, e channel.Envelope) error { replies <- e; return nil })})
	if err != nil {
		t.Fatal(err)
	}
	ag.Handle(context.Background(), channel.Envelope{Type: channel.TypeEvManifestReq, ID: "pull-fixture"})
	reply := waitFor(t, replies, "manifest error reply")
	if reply.ID != "pull-fixture" || reply.Type != channel.TypeEvManifest {
		t.Fatalf("missing error reply: %+v", reply)
	}
	if _, err := decodeManifest(reply.Payload); err == nil {
		t.Fatal("oversized metadata silently accepted")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "absent"), path); err != nil {
		t.Fatal(err)
	}
	if _, err := ag.sessionManifests(); err == nil {
		t.Fatal("accepted metadata symlink")
	}
}

func TestSessionMachineBindingMTLS(t *testing.T) {
	r := newRig(t)
	persistSession(t, r.evDir, sessionRecord(t, r.evDir, "zero", "fixture", nil))
	ag := r.startAgent("127.0.0.1:0", agentOpts{})
	// The transport still authenticates agent-01; payload claims another id.
	ag.cfg.Machine = "other-machine"
	if _, err := r.pull(); err == nil {
		t.Fatal("accepted payload machine different from authenticated machine")
	}
	if machines, err := r.archive.Machines(); err != nil || len(machines) != 0 {
		t.Fatalf("cross-machine archive write: %v %v", machines, err)
	}
	mb := r.syncer.register("bound-offer")
	msg := ManifestMsg{Machine: "other-machine", Sessions: []capture.SessionManifest{sessionRecord(t, r.evDir, "other-zero", "fixture", nil)}}
	if err := send(context.Background(), ag.sender, channel.TypeEvManifest, "bound-offer", msg); err != nil {
		t.Fatal(err)
	}
	env, err := r.syncer.next(context.Background(), mb)
	r.syncer.unregister("bound-offer")
	if err != nil {
		t.Fatal(err)
	}
	r.syncer.Handle(context.Background(), env) // now unsolicited, wrong machine
	if machines, _ := r.archive.Machines(); len(machines) != 0 {
		t.Fatal("wrong-machine push wrote metadata")
	}
}

func TestSessionPullLogsMismatchAndIncomplete(t *testing.T) {
	r := newRig(t)
	e := sessionSegment(t, r.evDir, "a.ndjson", "S", t0)
	m := sessionRecord(t, r.evDir, "S", "fixture", []capture.SegmentEntry{e})
	m.Records++ // internally valid root; count must be reconciled against objects
	persistSession(t, r.evDir, m)
	var logs bytes.Buffer
	r.syncer.log = slog.New(slog.NewTextHandler(&logs, nil))
	r.startAgent("127.0.0.1:0", agentOpts{})
	r.mustPull()
	if !strings.Contains(logs.String(), "status=mismatch") {
		t.Fatalf("mismatch not logged: %s", logs.String())
	}
	logs.Reset()
	if err := os.Remove(filepath.Join(r.archive.Root(), testAgent, "S", e.File)); err != nil {
		t.Fatal(err)
	}
	r.mustPull()
	if !strings.Contains(logs.String(), "status=incomplete") {
		t.Fatalf("incomplete not logged: %s", logs.String())
	}
}
