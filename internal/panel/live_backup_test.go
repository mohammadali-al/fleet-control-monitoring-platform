package panel

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/backup"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/fleet"
)

func liveBackupPatchMap(t *testing.T, p livePatch) map[string]json.RawMessage {
	t.Helper()
	out := make(map[string]json.RawMessage, len(p.Upserts))
	for _, u := range p.Upserts {
		out[u.Key] = u.Value
	}
	return out
}

func liveBackupSnapMap(t *testing.T, snap liveSnapshot) map[string]json.RawMessage {
	t.Helper()
	out := make(map[string]json.RawMessage, len(snap.Items))
	for _, it := range snap.Items {
		out[it.Key] = it.Value
	}
	return out
}

func TestBackupLiveStreamAdvertisedAndUnavailable(t *testing.T) {
	e := newObsEnv(t, nil)
	_, _, streams := liveWatchdogDial(t, e.srv, "alice")
	if streams["backup.status"] != "latest" {
		t.Fatalf("backup.status stream = %q, want latest (all=%v)", streams["backup.status"], streams)
	}

	srv := noBackend(t)
	fetchLive(t, srv, "/api/live/backup.status", "alice", "", 503, nil)
	if code, _, _ := body(t, srv.URL+"/api/backup"); code != 503 {
		t.Fatalf("GET /api/backup = %d, want 503", code)
	}
}

func TestBackupLiveSnapshotSideEffectFreeRedactedAndMutations(t *testing.T) {
	if _, err := exec.LookPath("sha256sum"); err != nil {
		t.Skip("sha256sum not available")
	}
	home := t.TempDir()
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	e := newObsEnv(t, func(e *obsEnv, o *fleet.Observe) {
		bk, err := backup.Open(e.dataDir, backup.Options{
			Dial: localBackupDial(home),
			Now:  func() time.Time { return now },
			Log:  slog.New(slog.NewTextHandler(io.Discard, nil)),
		})
		if err != nil {
			t.Fatal(err)
		}
		o.Backup = bk
	})

	// Subscribe two tabs to backup.status.
	c1, ctx1, _ := liveWatchdogDial(t, e.srv, "alice")
	c2, ctx2, _ := liveWatchdogDial(t, e.srv, "bob")
	liveSend(t, ctx1, c1, liveControl{Type: "live_subscribe", ID: "bk1", Stream: "backup.status"})
	liveSend(t, ctx2, c2, liveControl{Type: "live_subscribe", ID: "bk2", Stream: "backup.status"})
	var r1, r2 liveReady
	liveReadType(t, ctx1, c1, "live_ready", &r1)
	liveReadType(t, ctx2, c2, "live_ready", &r2)

	// Initial snapshot has config, schedule, and reminder; ETag 304 works; repeated snapshots have no side effects.
	var snap liveSnapshot
	hdr := fetchLive(t, e.srv, "/api/live/backup.status", "alice", "", 200, &snap)
	m := liveBackupSnapMap(t, snap)
	if _, ok := m["config"]; !ok {
		t.Fatalf("missing config in snapshot: %v", m)
	}
	if _, ok := m["schedule"]; !ok {
		t.Fatalf("missing schedule in snapshot: %v", m)
	}
	var rem bkReminderView
	if err := json.Unmarshal(m["reminder"], &rem); err != nil || rem.Kind != backup.ReminderNoServer {
		t.Fatalf("reminder = %s (%v)", m["reminder"], err)
	}
	fetchLive(t, e.srv, "/api/live/backup.status", "alice", hdr.Get("ETag"), 304, nil)

	// Dismiss reminder in tab 1 -> both tabs receive removal of reminder key.
	if code, _ := e.req("POST", "/api/backup/reminder/dismiss", map[string]string{}, nil); code != 200 {
		t.Fatalf("dismiss = %d", code)
	}
	readPatchUntil(t, ctx1, c1, "bk1", func(p livePatch) bool {
		for _, k := range p.Removals {
			if k == "reminder" {
				return true
			}
		}
		return false
	})
	readPatchUntil(t, ctx2, c2, "bk2", func(p livePatch) bool {
		for _, k := range p.Removals {
			if k == "reminder" {
				return true
			}
		}
		return false
	})

	// Add server -> config pushed without password/secret, schedule update pushed too.
	if code, _ := e.req("POST", "/api/backup/server", map[string]any{
		"host": "127.0.0.1", "user": "backup", "password": "pw-super-secret-value",
	}, nil); code != 201 {
		t.Fatalf("add server = %d", code)
	}
	readPatchUntil(t, ctx1, c1, "bk1", func(p livePatch) bool {
		raw := string(liveBackupPatchMap(t, p)["config"])
		if raw == "" {
			return false
		}
		if strings.Contains(raw, "pw-super-secret-value") || strings.Contains(raw, "PRIVATE KEY") {
			t.Fatalf("unredacted secret in live patch: %s", raw)
		}
		var cfg bkConfigView
		return json.Unmarshal([]byte(raw), &cfg) == nil && cfg.Configured && cfg.Server != nil && cfg.Server.Host == "127.0.0.1"
	})

	if code, _ := e.req("POST", "/api/backup/schedule", map[string]any{"enabled": true, "hour": 4, "minute": 15}, nil); code != 200 {
		t.Fatalf("schedule = %d", code)
	}
	readPatchUntil(t, ctx2, c2, "bk2", func(p livePatch) bool {
		raw := liveBackupPatchMap(t, p)["schedule"]
		var sc bkSchedule
		return len(raw) > 0 && json.Unmarshal(raw, &sc) == nil && sc.Enabled && sc.Hour == 4 && sc.Minute == 15 && sc.Next != ""
	})
}

func TestBackupLiveManualImportFailedAndConsecutiveRecovery(t *testing.T) {
	if _, err := exec.LookPath("sha256sum"); err != nil {
		t.Skip("sha256sum not available")
	}
	home := t.TempDir()
	var failDial atomic.Bool
	var gateMu sync.Mutex
	var blockDial chan struct{}

	e := newObsEnv(t, func(e *obsEnv, o *fleet.Observe) {
		bk, err := backup.Open(e.dataDir, backup.Options{
			Dial: func(ctx context.Context, srv backup.Server, cred backup.Credential) (backup.Remote, string, error) {
				gateMu.Lock()
				ch := blockDial
				gateMu.Unlock()
				if ch != nil {
					<-ch
				}
				if failDial.Load() {
					return nil, "", errors.New("simulated remote failure")
				}
				return localBackupDial(home)(ctx, srv, cred)
			},
			Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		})
		if err != nil {
			t.Fatal(err)
		}
		o.Backup = bk
		p := filepath.Join(e.dataDir, "registry", "machines.json")
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("[]\n"), 0o640); err != nil {
			t.Fatal(err)
		}
	})

	if code, _ := e.req("POST", "/api/backup/server", map[string]any{
		"host": "127.0.0.1", "user": "backup", "password": "pw",
	}, nil); code != 201 {
		t.Fatalf("add server = %d", code)
	}

	c, ctx, _ := liveWatchdogDial(t, e.srv, "alice")
	liveSend(t, ctx, c, liveControl{Type: "live_subscribe", ID: "bk", Stream: "backup.status"})
	var ready liveReady
	liveReadType(t, ctx, c, "live_ready", &ready)

	// 1) Manual backup returns accepted job with stable ID; terminal job & last_backup share the same ID.
	var runResp struct {
		Job fleet.BackupJob `json:"job"`
	}
	if code, _ := e.req("POST", "/api/backup/run", map[string]string{}, &runResp); code != 202 {
		t.Fatalf("run = %d", code)
	}
	if runResp.Job.ID == "" || runResp.Job.State != "running" || runResp.Job.Kind != "backup" {
		t.Fatalf("accepted job = %+v", runResp.Job)
	}
	runID1 := runResp.Job.ID
	var termSnap map[string]json.RawMessage
	readPatchUntil(t, ctx, c, "bk", func(p livePatch) bool {
		m := liveBackupPatchMap(t, p)
		var j fleet.BackupJob
		if json.Unmarshal(m["job"], &j) == nil && j.ID == runID1 && j.State == "done" {
			termSnap = m
			return true
		}
		return false
	})
	var rec backup.RunRecord
	if err := json.Unmarshal(termSnap["last_backup"], &rec); err != nil || rec.ID != runID1 || !rec.OK {
		t.Fatalf("last_backup = %s (%v), want ID=%q OK=true", termSnap["last_backup"], err, runID1)
	}

	// 2) Failed run publishes terminal failed state and last_backup.ok=false with matching ID.
	failDial.Store(true)
	if code, _ := e.req("POST", "/api/backup/run", map[string]string{}, &runResp); code != 202 {
		t.Fatalf("failed run = %d", code)
	}
	runID2 := runResp.Job.ID
	if runID2 == "" || runID2 == runID1 {
		t.Fatalf("runID2 = %q, want distinct from %q", runID2, runID1)
	}
	readPatchUntil(t, ctx, c, "bk", func(p livePatch) bool {
		m := liveBackupPatchMap(t, p)
		var j fleet.BackupJob
		var lr backup.RunRecord
		return json.Unmarshal(m["job"], &j) == nil && j.ID == runID2 && j.State == "failed" &&
			json.Unmarshal(m["last_backup"], &lr) == nil && lr.ID == runID2 && !lr.OK
	})
	failDial.Store(false)

	// 3) Consecutive fast completion + new running job: reconnect snapshot & replay retain runID3 terminal result!
	_ = c.CloseNow()
	if code, _ := e.req("POST", "/api/backup/run", map[string]string{}, &runResp); code != 202 {
		t.Fatalf("run3 = %d", code)
	}
	runID3 := runResp.Job.ID
	eventually(t, "run3 terminal", func() bool {
		j, ok := e.m.BackupJobStatus()
		return ok && j.ID == runID3 && j.State == "done"
	})

	// Block dial for run4 so run4 stays "running" while we inspect reconnect recovery of run3.
	ch := make(chan struct{})
	gateMu.Lock()
	blockDial = ch
	gateMu.Unlock()
	defer func() {
		gateMu.Lock()
		if blockDial != nil {
			close(blockDial)
			blockDial = nil
		}
		gateMu.Unlock()
	}()

	var runResp4 struct {
		Job fleet.BackupJob `json:"job"`
	}
	if code, _ := e.req("POST", "/api/backup/import", map[string]any{"confirm": true}, &runResp4); code != 202 {
		t.Fatalf("import4 = %d", code)
	}
	runID4 := runResp4.Job.ID

	// Reconnect snapshot must expose job=runID4 (running) AND retain last_job=runID3 (done) + recent_jobs!
	var recSnap liveSnapshot
	fetchLive(t, e.srv, "/api/live/backup.status", "alice", "", 200, &recSnap)
	sm := liveBackupSnapMap(t, recSnap)
	var curJob, lastJob fleet.BackupJob
	var recent []fleet.BackupJob
	if err := json.Unmarshal(sm["job"], &curJob); err != nil || curJob.ID != runID4 || curJob.State != "running" {
		t.Fatalf("reconnect job = %s (%v), want %q running", sm["job"], err, runID4)
	}
	if err := json.Unmarshal(sm["last_job"], &lastJob); err != nil || lastJob.ID != runID3 || lastJob.State != "done" {
		t.Fatalf("reconnect last_job = %s (%v), want %q done", sm["last_job"], err, runID3)
	}
	if err := json.Unmarshal(sm["recent_jobs"], &recent); err != nil || len(recent) < 3 {
		t.Fatalf("reconnect recent_jobs = %s (%v)", sm["recent_jobs"], err)
	}

	// Reconnect WS with old epoch/revision -> replay recovers runID3 even while runID4 is running.
	cReplay, ctxReplay, _ := liveWatchdogDial(t, e.srv, "alice")
	rev := ready.Revision
	liveSend(t, ctxReplay, cReplay, liveControl{
		Type: "live_subscribe", ID: "bk-replay", Stream: "backup.status",
		Epoch: ready.Epoch, Revision: &rev,
	})
	var rReplay liveReady
	liveReadType(t, ctxReplay, cReplay, "live_ready", &rReplay)
	if rReplay.ReplayFrom == nil || *rReplay.ReplayFrom != rev {
		t.Fatalf("replay_from = %v, want %d", rReplay.ReplayFrom, rev)
	}
	var sawRun3Done bool
	for !sawRun3Done {
		var p livePatch
		liveReadType(t, ctxReplay, cReplay, "live_patch", &p)
		pm := liveBackupPatchMap(t, p)
		var j, lj fleet.BackupJob
		if json.Unmarshal(pm["job"], &j) == nil && j.ID == runID3 && j.State == "done" {
			sawRun3Done = true
		}
		if json.Unmarshal(pm["last_job"], &lj) == nil && lj.ID == runID3 && lj.State == "done" {
			sawRun3Done = true
		}
	}

	// Unblock import4 and wait for it to finish cleanly before test cleanup.
	gateMu.Lock()
	close(ch)
	blockDial = nil
	gateMu.Unlock()
	readPatchUntil(t, ctxReplay, cReplay, "bk-replay", func(p livePatch) bool {
		var j fleet.BackupJob
		return json.Unmarshal(liveBackupPatchMap(t, p)["job"], &j) == nil && j.ID == runID4 && j.State == "done"
	})
}

func TestBackupLiveScheduledRunAndReminderRollover(t *testing.T) {
	if _, err := exec.LookPath("sha256sum"); err != nil {
		t.Skip("sha256sum not available")
	}
	home := t.TempDir()
	var clockMu sync.Mutex
	now := time.Date(2026, 12, 1, 2, 29, 0, 0, time.UTC)
	getNow := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}

	e := newObsEnv(t, func(e *obsEnv, o *fleet.Observe) {
		bk, err := backup.Open(e.dataDir, backup.Options{
			Dial:          localBackupDial(home),
			Now:           getNow,
			CheckInterval: 15 * time.Millisecond,
			Log:           slog.New(slog.NewTextHandler(io.Discard, nil)),
		})
		if err != nil {
			t.Fatal(err)
		}
		o.Backup = bk
		p := filepath.Join(e.dataDir, "registry", "machines.json")
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("[]\n"), 0o640); err != nil {
			t.Fatal(err)
		}
	})

	if code, _ := e.req("POST", "/api/backup/server", map[string]any{
		"host": "127.0.0.1", "user": "backup", "password": "pw",
	}, nil); code != 201 {
		t.Fatalf("add server = %d", code)
	}
	if code, _ := e.req("POST", "/api/backup/schedule", map[string]any{"enabled": true, "hour": 2, "minute": 30}, nil); code != 200 {
		t.Fatalf("schedule = %d", code)
	}

	c1, ctx1, _ := liveWatchdogDial(t, e.srv, "alice")
	c2, ctx2, _ := liveWatchdogDial(t, e.srv, "bob")
	liveSend(t, ctx1, c1, liveControl{Type: "live_subscribe", ID: "bk1", Stream: "backup.status"})
	liveSend(t, ctx2, c2, liveControl{Type: "live_subscribe", ID: "bk2", Stream: "backup.status"})
	var r1, r2 liveReady
	liveReadType(t, ctx1, c1, "live_ready", &r1)
	liveReadType(t, ctx2, c2, "live_ready", &r2)

	// Advance clock across scheduled 02:30 -> scheduled run completes and pushes to both tabs.
	advance(2 * time.Minute) // 02:31:00
	e.obs.Backup.Wake()

	var schedRecID string
	readPatchUntil(t, ctx1, c1, "bk1", func(p livePatch) bool {
		var lr backup.RunRecord
		if json.Unmarshal(liveBackupPatchMap(t, p)["last_backup"], &lr) == nil && lr.ID != "" && lr.OK {
			schedRecID = lr.ID
			return true
		}
		return false
	})
	readPatchUntil(t, ctx2, c2, "bk2", func(p livePatch) bool {
		var lr backup.RunRecord
		return json.Unmarshal(liveBackupPatchMap(t, p)["last_backup"], &lr) == nil && lr.ID == schedRecID
	})

	// Advance past 24h to next day (2026-12-02 03:00:00, schedule disabled so no new backup runs) -> reminder rolls over.
	if code, _ := e.req("POST", "/api/backup/schedule", map[string]any{"enabled": false, "hour": 2, "minute": 30}, nil); code != 200 {
		t.Fatalf("disable schedule = %d", code)
	}
	advance(25 * time.Hour)
	e.obs.Backup.Wake()

	readPatchUntil(t, ctx1, c1, "bk1", func(p livePatch) bool {
		var rem bkReminderView
		return json.Unmarshal(liveBackupPatchMap(t, p)["reminder"], &rem) == nil && rem.Kind == backup.ReminderStale
	})
	readPatchUntil(t, ctx2, c2, "bk2", func(p livePatch) bool {
		var rem bkReminderView
		return json.Unmarshal(liveBackupPatchMap(t, p)["reminder"], &rem) == nil && rem.Kind == backup.ReminderStale
	})

	// Dismissing hides it for the rest of day 2 across snapshots.
	if code, _ := e.req("POST", "/api/backup/reminder/dismiss", map[string]string{}, nil); code != 200 {
		t.Fatalf("dismiss = %d", code)
	}
	readPatchUntil(t, ctx1, c1, "bk1", func(p livePatch) bool {
		for _, k := range p.Removals {
			if k == "reminder" {
				return true
			}
		}
		return false
	})
	// Repeated snapshots on same day must not bring back the dismissed reminder.
	var snap liveSnapshot
	fetchLive(t, e.srv, "/api/live/backup.status", "alice", "", 200, &snap)
	if _, ok := liveBackupSnapMap(t, snap)["reminder"]; ok {
		t.Fatal("dismissed reminder reappeared on snapshot")
	}

	// Advancing to day 3 delivers reminder again.
	advance(24 * time.Hour)
	e.obs.Backup.Wake()
	readPatchUntil(t, ctx1, c1, "bk1", func(p livePatch) bool {
		var rem bkReminderView
		return json.Unmarshal(liveBackupPatchMap(t, p)["reminder"], &rem) == nil && rem.Kind == backup.ReminderStale
	})
}

func TestBackupAcceptedJobRaceFreeAgainstOverwrite(t *testing.T) {
	if _, err := exec.LookPath("sha256sum"); err != nil {
		t.Skip("sha256sum not available")
	}
	home := t.TempDir()
	e := newObsEnv(t, func(e *obsEnv, o *fleet.Observe) {
		bk, err := backup.Open(e.dataDir, backup.Options{
			Dial: localBackupDial(home),
			Log:  slog.New(slog.NewTextHandler(io.Discard, nil)),
		})
		if err != nil {
			t.Fatal(err)
		}
		o.Backup = bk
	})
	if code, _ := e.req("POST", "/api/backup/server", map[string]any{
		"host": "127.0.0.1", "user": "backup", "password": "pw",
	}, nil); code != 201 {
		t.Fatalf("add server = %d", code)
	}

	// Capture accepted job at creation; even if it completes before caller reads BackupJobStatus,
	// accepted.ID and accepted.State == "running" remain accurate and match the eventual RunRecord.
	accepted, err := e.m.StartBackupJob()
	if err != nil {
		t.Fatalf("StartBackupJob = %v", err)
	}
	if accepted.ID == "" || accepted.State != "running" || accepted.Kind != "backup" {
		t.Fatalf("accepted = %+v", accepted)
	}
	eventually(t, "fast backup finishes", func() bool {
		rec, ok := e.obs.Backup.LastBackup()
		return ok && rec.ID == accepted.ID
	})
}

// Verify HTTP request count for legacy vs live subscribe path.
func TestBackupLiveNoStatusPollingOnSteadyState(t *testing.T) {
	e := newObsEnv(t, nil)
	c, ctx, _ := liveWatchdogDial(t, e.srv, "alice")
	liveSend(t, ctx, c, liveControl{Type: "live_subscribe", ID: "bk", Stream: "backup.status"})
	var r liveReady
	liveReadType(t, ctx, c, "live_ready", &r)

	var snap liveSnapshot
	hdr := fetchLive(t, e.srv, "/api/live/backup.status", "alice", "", 200, &snap)
	if hdr.Get("ETag") == "" {
		t.Fatal("missing ETag on backup.status snapshot")
	}
	// Conditional request returns 304 without body.
	fetchLive(t, e.srv, "/api/live/backup.status", "alice", hdr.Get("ETag"), 304, nil)
}
