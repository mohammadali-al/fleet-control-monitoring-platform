package panel

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/agent"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/baseline"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/config"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/exec"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/fleet"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/fleet/fleettest"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/maneuver"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/project"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/registry"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/web"
)

func openPlanningLiveEnv(t *testing.T, withAgents bool) (*fleet.Manager, *httptest.Server, string) {
	t.Helper()
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	dataDir := t.TempDir()

	reg := registry.New()
	var mt *fleettest.MTLS
	var linkFactory fleet.LinkFactory
	if withAgents {
		var err error
		mt, err = fleettest.NewMTLS()
		if err != nil {
			t.Fatal(err)
		}
		linkFactory = mt.Factory()
		ra, err := mt.StartAgent("w1", agent.Config{DataDir: t.TempDir(), TermGrace: 200 * time.Millisecond, Logger: quiet})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = ra.Stop() })
		mon, err := mt.StartMonitor("mon1", agent.MonitorConfig{Logger: quiet})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = mon.Stop() })
		for _, mc := range []registry.Machine{
			{ID: "w1", Role: registry.RoleWorker, ConnectMode: registry.ConnectModeServerDial, PrivateIPs: []string{"127.0.0.1"}, Provisioned: true},
			{ID: "mon1", Role: registry.RoleMonitor, ConnectMode: registry.ConnectModeServerDial, PrivateIPs: []string{"127.0.0.1"}, Provisioned: true},
		} {
			if err := reg.Add(mc); err != nil {
				t.Fatal(err)
			}
		}
	}

	gate, err := exec.NewGate([]byte("panel-secret"), nil)
	if err != nil {
		t.Fatal(err)
	}
	mgr, err := fleet.New(fleet.Config{
		Registry:     reg,
		Gate:         gate,
		NewLink:      linkFactory,
		PollInterval: 10 * time.Millisecond,
		GateSecret:   []byte("panel-secret"),
		DataDir:      dataDir,
		Logger:       quiet,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := mgr.EnableObserve(dataDir); err != nil {
		t.Fatalf("EnableObserve: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	mgr.Start(ctx)
	t.Cleanup(func() { cancel(); mgr.Close() })

	if withAgents {
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			w1, ok1 := mgr.Machine("w1")
			m1, ok2 := mgr.Machine("mon1")
			if ok1 && ok2 && w1.State == fleet.StateOnline && m1.State == fleet.StateOnline {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
	}

	h, err := New(Options{Assets: web.FS, Templates: web.Templates, Backend: mgr, Logger: quiet})
	if err != nil {
		t.Fatalf("panel.New: %v", err)
	}
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	return mgr, ts, dataDir
}

func TestPlanningLiveStreamsAdvertisedAndBaselineCRUD(t *testing.T) {
	_, ts, _ := openPlanningLiveEnv(t, false)

	c, ctx := liveDial(t, ts, "?live=1", "alice")
	var hello struct {
		Type string
		Live struct {
			Version int
			Streams map[string]string
		}
	}
	liveRead(t, ctx, c, &hello)
	for _, stream := range []string{"projects", "maneuver.definitions", "maneuver.runs", "baseline.items", "monitor.config"} {
		if hello.Live.Streams[stream] != "latest" {
			t.Fatalf("stream %q advertised = %q, want latest (all: %v)", stream, hello.Live.Streams[stream], hello.Live.Streams)
		}
	}

	// Subscribe to baseline.items and fetch initial empty snapshot.
	liveSend(t, ctx, c, liveControl{Type: "live_subscribe", ID: "b1", Stream: "baseline.items"})
	var ready liveReady
	liveReadType(t, ctx, c, "live_ready", &ready)
	var snap liveSnapshot
	fetchLive(t, ts, "/api/live/baseline.items", "alice", "", 200, &snap)
	if len(snap.Items) != 0 {
		t.Fatalf("initial baseline items = %d, want 0", len(snap.Items))
	}

	// Failed create must not emit any projection change.
	status, _ := doJSON(t, http.MethodPost, ts.URL+"/api/baseline", map[string]any{
		"name":             "",
		"command_template": "echo hi",
	}, nil)
	if status != http.StatusBadRequest {
		t.Fatalf("invalid baseline status = %d, want 400", status)
	}

	// Create -> patch upsert.
	status, raw := doJSON(t, http.MethodPost, ts.URL+"/api/baseline", map[string]any{
		"id":               "echo-test",
		"name":             "Echo test",
		"command_template": "echo {msg}",
		"defaults":         map[string]string{"msg": "hello"},
	}, map[string]string{"Remote-User": "alice"})
	if status != http.StatusCreated {
		t.Fatalf("create baseline = %d (%s)", status, raw)
	}
	var p1 livePatch
	liveReadType(t, ctx, c, "live_patch", &p1)
	if len(p1.Upserts) != 1 || p1.Upserts[0].Key != "echo-test" {
		t.Fatalf("baseline create patch = %+v", p1)
	}

	// Update -> patch upsert.
	status, raw = doJSON(t, http.MethodPut, ts.URL+"/api/baseline/echo-test", map[string]any{
		"name":             "Echo updated",
		"command_template": "echo {msg}",
	}, map[string]string{"Remote-User": "alice"})
	if status != http.StatusOK {
		t.Fatalf("update baseline = %d (%s)", status, raw)
	}
	var p2 livePatch
	liveReadType(t, ctx, c, "live_patch", &p2)
	if len(p2.Upserts) != 1 || p2.Upserts[0].Key != "echo-test" {
		t.Fatalf("baseline update patch = %+v", p2)
	}

	// Duplicate -> patch upsert with new ID.
	status, raw = doJSON(t, http.MethodPost, ts.URL+"/api/baseline/echo-test/duplicate", map[string]any{
		"name": "Echo clone",
	}, map[string]string{"Remote-User": "alice"})
	if status != http.StatusCreated {
		t.Fatalf("duplicate baseline = %d (%s)", status, raw)
	}
	var dupResp baselineItemResponse
	_ = json.Unmarshal(raw, &dupResp)
	var p3 livePatch
	liveReadType(t, ctx, c, "live_patch", &p3)
	if len(p3.Upserts) != 1 || p3.Upserts[0].Key != dupResp.Item.ID {
		t.Fatalf("baseline duplicate patch = %+v", p3)
	}

	// Delete -> patch removal.
	status, _ = doJSON(t, http.MethodDelete, ts.URL+"/api/baseline/"+dupResp.Item.ID, nil, nil)
	if status != http.StatusOK {
		t.Fatalf("delete baseline = %d", status)
	}
	var p4 livePatch
	liveReadType(t, ctx, c, "live_patch", &p4)
	if !slices.Equal(p4.Removals, []string{dupResp.Item.ID}) {
		t.Fatalf("baseline delete patch removals = %v, want [%s]", p4.Removals, dupResp.Item.ID)
	}
}

func TestManeuverDefinitionsLiveCRUDAndFailedWriteIsolation(t *testing.T) {
	_, ts, dataDir := openPlanningLiveEnv(t, false)

	status, raw := doJSON(t, http.MethodPost, ts.URL+"/api/baseline", map[string]any{
		"id":               "b1",
		"name":             "Echo",
		"command_template": "echo {ip}",
	}, nil)
	if status != http.StatusCreated {
		t.Fatalf("seed baseline = %d (%s)", status, raw)
	}

	c, ctx := liveDial(t, ts, "?live=1", "alice")
	var hello map[string]any
	liveRead(t, ctx, c, &hello)
	liveSend(t, ctx, c, liveControl{Type: "live_subscribe", ID: "mdefs", Stream: "maneuver.definitions"})
	var ready liveReady
	liveReadType(t, ctx, c, "live_ready", &ready)
	var snap liveSnapshot
	fetchLive(t, ts, "/api/live/maneuver.definitions", "alice", "", 200, &snap)

	// Create maneuver.
	status, raw = doJSON(t, http.MethodPost, ts.URL+"/api/maneuvers", map[string]any{
		"id":        "m1",
		"name":      "Alpha",
		"target":    map[string]string{"ip": "127.0.0.1"},
		"total_sec": 30,
		"pattern":   map[string]any{"type": "all"},
		"timeline":  []map[string]any{{"baseline_id": "b1", "start_sec": 0, "duration_sec": 10, "replicas": 1}},
		"agents":    []string{"w1"},
	}, nil)
	if status != http.StatusCreated {
		t.Fatalf("create maneuver = %d (%s)", status, raw)
	}
	var p1 livePatch
	liveReadType(t, ctx, c, "live_patch", &p1)
	if len(p1.Upserts) != 1 || p1.Upserts[0].Key != "m1" {
		t.Fatalf("create patch = %+v", p1)
	}

	// Simulate failed disk write (chmod projects dir read-only) and verify it does NOT pollute projection.
	projDir := filepath.Join(dataDir, config.ProjectsDirName)
	if err := os.Chmod(projDir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(projDir, 0o750) })
	status, _ = doJSON(t, http.MethodPost, ts.URL+"/api/maneuvers", map[string]any{
		"id":        "m-fail",
		"name":      "ShouldFail",
		"target":    map[string]string{"ip": "127.0.0.1"},
		"total_sec": 30,
		"pattern":   map[string]any{"type": "all"},
		"timeline":  []map[string]any{{"baseline_id": "b1", "start_sec": 0, "duration_sec": 10, "replicas": 1}},
		"agents":    []string{"w1"},
	}, nil)
	if status == http.StatusCreated {
		t.Fatalf("expected disk write failure, got 201")
	}
	_ = os.Chmod(projDir, 0o750)

	// Duplicate and delete m1.
	status, raw = doJSON(t, http.MethodPost, ts.URL+"/api/maneuvers/m1/duplicate", map[string]any{"name": "Alpha Copy"}, nil)
	if status != http.StatusCreated {
		t.Fatalf("duplicate maneuver = %d (%s)", status, raw)
	}
	var dup maneuverResponse
	_ = json.Unmarshal(raw, &dup)
	var p2 livePatch
	liveReadType(t, ctx, c, "live_patch", &p2)
	if len(p2.Upserts) != 1 || p2.Upserts[0].Key != dup.Maneuver.ID {
		t.Fatalf("duplicate patch = %+v (m-fail leaked?)", p2)
	}

	var checkSnap liveSnapshot
	fetchLive(t, ts, "/api/live/maneuver.definitions", "alice", "", 200, &checkSnap)
	for _, it := range checkSnap.Items {
		if it.Key == "m-fail" {
			t.Fatalf("failed write m-fail leaked into live snapshot")
		}
	}

	status, _ = doJSON(t, http.MethodDelete, ts.URL+"/api/maneuvers/"+dup.Maneuver.ID, nil, nil)
	if status != http.StatusOK {
		t.Fatalf("delete maneuver = %d", status)
	}
	var p3 livePatch
	liveReadType(t, ctx, c, "live_patch", &p3)
	if !slices.Equal(p3.Removals, []string{dup.Maneuver.ID}) {
		t.Fatalf("delete patch removals = %v", p3.Removals)
	}
}

func TestProjectsAndManeuverRunsLiveLifecycleAndAtomicLockCut(t *testing.T) {
	mgr, ts, _ := openPlanningLiveEnv(t, true)

	// Seed baseline + maneuver.
	if _, err := mgr.Baseline().Create(baseline.ItemSpec{
		ID:              "sleep-job",
		Name:            "Sleep job",
		CommandTemplate: "sleep 30",
	}, "op"); err != nil {
		t.Fatal(err)
	}
	mv, err := mgr.ManeuverStore().Create(maneuver.Spec{
		ID:       "mv-sleep",
		Name:     "Sleep maneuver",
		Target:   maneuver.Target{IP: "127.0.0.1"},
		TotalSec: 60,
		Pattern:  maneuver.PatternConfig{Type: maneuver.PatternAllInOne},
		Timeline: []maneuver.TimelineItem{{ID: "i1", BaselineID: "sleep-job", StartSec: 0, DurationSec: 30, Replicas: 1}},
		Agents:   []string{"w1"},
	}, "op")
	if err != nil {
		t.Fatal(err)
	}

	// Connect both a live client (projects + maneuver.runs + monitor.config) and a legacy client (maneuver events).
	c, ctx := liveDial(t, ts, "?live=1", "alice")
	var hello map[string]any
	liveRead(t, ctx, c, &hello)

	legacyConn, legacyCtx := liveDial(t, ts, "", "bob")
	var legacyHello map[string]any
	liveRead(t, legacyCtx, legacyConn, &legacyHello)

	liveSend(t, ctx, c, liveControl{Type: "live_subscribe", ID: "proj", Stream: "projects"})
	var readyProj liveReady
	liveReadType(t, ctx, c, "live_ready", &readyProj)
	var snapProj liveSnapshot
	fetchLive(t, ts, "/api/live/projects", "alice", "", 200, &snapProj)

	liveSend(t, ctx, c, liveControl{Type: "live_subscribe", ID: "runs", Stream: "maneuver.runs"})
	var readyRuns liveReady
	liveReadType(t, ctx, c, "live_ready", &readyRuns)
	var snapRuns liveSnapshot
	fetchLive(t, ts, "/api/live/maneuver.runs", "alice", "", 200, &snapRuns)

	// Create project and test via HTTP.
	status, raw := doJSON(t, http.MethodPost, ts.URL+"/api/projects", map[string]any{
		"id":   "proj-1",
		"name": "Engagement One",
	}, map[string]string{"Remote-User": "alice"})
	if status != http.StatusCreated {
		t.Fatalf("create project = %d (%s)", status, raw)
	}
	status, raw = doJSON(t, http.MethodPost, ts.URL+"/api/projects/proj-1/tests", map[string]any{
		"id":          "test-1",
		"name":        "Load Test 1",
		"maneuver_id": mv.ID,
	}, map[string]string{"Remote-User": "alice"})
	if status != http.StatusCreated {
		t.Fatalf("create test = %d (%s)", status, raw)
	}

	// Start test (acquires lock, creates monitor job, starts maneuver, attaches run).
	status, raw = doJSON(t, http.MethodPost, ts.URL+"/api/projects/proj-1/tests/test-1/start", map[string]any{
		"create_monitor": true,
		"lead_ms":        500,
	}, map[string]string{"Remote-User": "alice"})
	if status != http.StatusAccepted {
		t.Fatalf("start test = %d (%s)", status, raw)
	}
	var startRes fleet.StartProjectTestResult
	_ = json.Unmarshal(raw, &startRes)

	// Verify legacy /ws/events still receives maneuver event frames.
	legacyGotManeuver := false
	for !legacyGotManeuver {
		var m eventMsg
		liveRead(t, legacyCtx, legacyConn, &m)
		if m.Type == "maneuver" && m.Maneuver != nil && m.Maneuver.RunID == startRes.Run.RunID {
			legacyGotManeuver = true
		}
	}

	// Verify live projects patches never show a terminal row with a phantom lock, and reach running with lock.
	sawRunningWithLock := false
	var lastProjRev uint64 = readyProj.Revision
	var lastRunsRev uint64 = readyRuns.Revision
	var sawReadyAck, sawRunStarted bool

	checkProjDelta := func(p livePatch) {
		var meta projectsMeta
		if len(p.Meta) > 0 {
			_ = json.Unmarshal(p.Meta, &meta)
		}
		for _, u := range p.Upserts {
			if u.Key == "t:proj-1:test-1" {
				var tst project.Test
				_ = json.Unmarshal(u.Value, &tst)
				if tst.Status == project.StatusRunning && len(p.Meta) > 0 && meta.Active != nil && meta.Active.TestID == "test-1" {
					sawRunningWithLock = true
				}
				if project.IsFinishedStatus(tst.Status) && meta.Active != nil {
					t.Fatalf("phantom lock alongside terminal test row: test=%+v meta=%+v", tst, meta)
				}
			}
		}
	}

	drainUntil := time.Now().Add(4 * time.Second)
	for time.Now().Before(drainUntil) && (!sawRunningWithLock || !sawReadyAck || !sawRunStarted) {
		var p livePatch
		readCtx, cancelRead := context.WithTimeout(ctx, 2*time.Second)
		_, b, err := c.Read(readCtx)
		cancelRead()
		if err != nil {
			t.Fatalf("ws read waiting for running: %v", err)
		}
		var hdr struct{ Type, ID string }
		_ = json.Unmarshal(b, &hdr)
		if hdr.Type != "live_patch" {
			continue
		}
		_ = json.Unmarshal(b, &p)
		switch hdr.ID {
		case "proj":
			lastProjRev = p.Revision
			checkProjDelta(p)
		case "runs":
			lastRunsRev = p.Revision
			for _, u := range p.Upserts {
				if u.Key == startRes.Run.RunID {
					var run fleet.ManeuverRun
					_ = json.Unmarshal(u.Value, &run)
					if run.Agents["w1"].State == "ready" || run.Agents["w1"].State == "running" {
						sawReadyAck = true
					}
					if run.State == fleet.ManeuverStateRunning {
						sawRunStarted = true
					}
				}
			}
		}
	}
	if !sawRunningWithLock || !sawRunStarted {
		t.Fatalf("did not observe running test with lock (%t) and running maneuver (%t)", sawRunningWithLock, sawRunStarted)
	}

	// Stop the test and verify atomic lock release in the same delta as terminal test status.
	status, raw = doJSON(t, http.MethodPost, ts.URL+"/api/projects/proj-1/tests/test-1/stop", map[string]any{
		"reason": "done checking",
	}, map[string]string{"Remote-User": "alice"})
	if status != http.StatusOK {
		t.Fatalf("stop test = %d (%s)", status, raw)
	}

	sawTerminalWithoutLock := false
	sawStoppedRun := false
	stopDeadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(stopDeadline) && (!sawTerminalWithoutLock || !sawStoppedRun) {
		readCtx, cancelRead := context.WithTimeout(ctx, 2*time.Second)
		_, b, err := c.Read(readCtx)
		cancelRead()
		if err != nil {
			t.Fatalf("ws read waiting for stop: %v", err)
		}
		var p livePatch
		_ = json.Unmarshal(b, &p)
		if p.Type != "live_patch" {
			continue
		}
		switch p.ID {
		case "proj":
			lastProjRev = p.Revision
			checkProjDelta(p)
			var meta projectsMeta
			if len(p.Meta) > 0 {
				_ = json.Unmarshal(p.Meta, &meta)
			}
			for _, u := range p.Upserts {
				if u.Key == "t:proj-1:test-1" {
					var tst project.Test
					_ = json.Unmarshal(u.Value, &tst)
					if tst.Status == project.StatusCompleted && len(p.Meta) > 0 && meta.Active == nil {
						sawTerminalWithoutLock = true
					}
				}
			}
		case "runs":
			lastRunsRev = p.Revision
			for _, u := range p.Upserts {
				if u.Key == startRes.Run.RunID {
					var run fleet.ManeuverRun
					_ = json.Unmarshal(u.Value, &run)
					if run.State == fleet.ManeuverStateStopped {
						sawStoppedRun = true
					}
				}
			}
		}
	}
	if !sawTerminalWithoutLock || !sawStoppedRun {
		t.Fatalf("did not observe atomic terminal test without lock (%t) and stopped run (%t)", sawTerminalWithoutLock, sawStoppedRun)
	}
	_ = lastProjRev
	_ = lastRunsRev

	// Test rollback on start failure (create second test referencing offline worker w2).
	if _, err := mgr.ManeuverStore().Update(mv.ID, maneuver.Spec{
		Name:     mv.Name,
		Target:   mv.Target,
		TotalSec: mv.TotalSec,
		Pattern:  mv.Pattern,
		Timeline: mv.Timeline,
		Agents:   []string{"w-missing"},
	}, "op"); err != nil {
		t.Fatal(err)
	}
	status, raw = doJSON(t, http.MethodPost, ts.URL+"/api/projects/proj-1/tests", map[string]any{
		"id":          "test-rollback",
		"name":        "Rollback Test",
		"maneuver_id": mv.ID,
	}, nil)
	if status != http.StatusCreated {
		t.Fatalf("create rollback test = %d (%s)", status, raw)
	}
	status, _ = doJSON(t, http.MethodPost, ts.URL+"/api/projects/proj-1/tests/test-rollback/start", map[string]any{
		"monitor_job_id": startRes.Test.Monitor.JobID,
	}, nil)
	if status == http.StatusAccepted {
		t.Fatalf("expected start failure for missing worker, got 202")
	}
	// Snapshot after rollback must show test-rollback back in planned and active lock == nil.
	time.Sleep(80 * time.Millisecond)
	var afterRollback liveSnapshot
	fetchLive(t, ts, "/api/live/projects", "alice", "", 200, &afterRollback)
	var metaAfter projectsMeta
	_ = json.Unmarshal(afterRollback.Meta, &metaAfter)
	if metaAfter.Active != nil {
		t.Fatalf("expected nil active lock after rollback, got %+v", metaAfter.Active)
	}
	for _, it := range afterRollback.Items {
		if it.Key == "t:proj-1:test-rollback" {
			var tst project.Test
			_ = json.Unmarshal(it.Value, &tst)
			if tst.Status != project.StatusPlanned {
				t.Fatalf("expected test-rollback status planned after rollback, got %s", tst.Status)
			}
		}
	}
}

func TestManeuverRunsRetentionOrderAndMissedAck(t *testing.T) {
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	dataDir := t.TempDir()
	reg := registry.New()
	// Worker registered as offline so StartManeuver fails fast or use manual link.
	// Better: use real in-process agent with short lead time for missed ACK, plus direct StartManeuver fail/abort.
	mt, err := fleettest.NewMTLS()
	if err != nil {
		t.Fatal(err)
	}
	ra, err := mt.StartAgent("w1", agent.Config{DataDir: t.TempDir(), TermGrace: 100 * time.Millisecond, Logger: quiet})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ra.Stop() })
	if err := reg.Add(registry.Machine{ID: "w1", Role: registry.RoleWorker, ConnectMode: registry.ConnectModeServerDial, PrivateIPs: []string{"127.0.0.1"}, Provisioned: true}); err != nil {
		t.Fatal(err)
	}
	gate, _ := exec.NewGate([]byte("panel-secret"), nil)
	mgr, err := fleet.New(fleet.Config{
		Registry:     reg,
		Gate:         gate,
		NewLink:      mt.Factory(),
		PollInterval: 10 * time.Millisecond,
		GateSecret:   []byte("panel-secret"),
		DataDir:      dataDir,
		Logger:       quiet,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	mgr.Start(ctx)
	t.Cleanup(func() { cancel(); mgr.Close() })

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if mc, ok := mgr.Machine("w1"); ok && mc.State == fleet.StateOnline {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	h, err := New(Options{Assets: web.FS, Templates: web.Templates, Backend: mgr, Logger: quiet})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)

	c, wsCtx := liveDial(t, ts, "?live=1", "alice")
	var hello map[string]any
	liveRead(t, wsCtx, c, &hello)
	liveSend(t, wsCtx, c, liveControl{Type: "live_subscribe", ID: "runs", Stream: "maneuver.runs"})
	var ready liveReady
	liveReadType(t, wsCtx, c, "live_ready", &ready)
	var snap liveSnapshot
	fetchLive(t, ts, "/api/live/maneuver.runs", "alice", "", 200, &snap)

	past := time.Now().UTC().Add(-time.Second)
	plan := maneuver.MaterializedPlan{
		ManeuverID: "mv-miss",
		Name:       "Missed ACK test",
		Target:     maneuver.Target{IP: "127.0.0.1"},
		TotalSec:   10,
		Pattern:    maneuver.PatternConfig{Type: maneuver.PatternAllInOne},
		Items:      []maneuver.MaterializedItem{{ItemID: "i1", BaselineID: "b1", Name: "Echo", Command: "echo hi", StartSec: 0, DurationSec: 2, Replicas: 1}},
		Agents:     []string{"w1"},
	}

	// Trigger > 100 runs with past StartAt so they abort quickly (missed ACK) and exercise eviction!
	var firstRunID, lastRunID string
	for i := 0; i < 102; i++ {
		r, err := mgr.StartManeuver(context.Background(), fleet.StartManeuverRequest{
			ManeuverID: fmt.Sprintf("mv-%03d", i),
			Plan:       &plan,
			User:       "alice",
			StartAt:    &past,
		})
		if err != nil {
			t.Fatalf("StartManeuver %d: %v", i, err)
		}
		if i == 0 {
			firstRunID = r.RunID
		}
		lastRunID = r.RunID
		// Wait briefly for abortUnackedRun to mark it terminal before exceeding 100.
		if i < 5 {
			time.Sleep(15 * time.Millisecond)
		}
	}

	// Wait for coalesced eviction & terminal state to settle.
	var finalSnap liveSnapshot
	settleDeadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(settleDeadline) {
		fetchLive(t, ts, "/api/live/maneuver.runs", "alice", "", 200, &finalSnap)
		var meta maneuverRunsMeta
		_ = json.Unmarshal(finalSnap.Meta, &meta)
		hasFirst := false
		hasLast := false
		lastAborted := false
		for _, it := range finalSnap.Items {
			if it.Key == firstRunID {
				hasFirst = true
			}
			if it.Key == lastRunID {
				hasLast = true
				var run fleet.ManeuverRun
				_ = json.Unmarshal(it.Value, &run)
				lastAborted = run.State == fleet.ManeuverStateAborted && (run.Agents["w1"].State == "missed" || strings.Contains(run.Error, "ACK") || run.Error != "")
			}
		}
		if len(finalSnap.Items) <= 100 && !hasFirst && hasLast && lastAborted && len(meta.Order) > 0 && meta.Order[0] == lastRunID {
			return
		}
		time.Sleep(40 * time.Millisecond)
	}
	t.Fatalf("retention/order/missed-ack assertion did not settle: items=%d", len(finalSnap.Items))
}

func TestProjectsReconnectDuringTransitionAndActiveRename(t *testing.T) {
	mgr, ts, _ := openPlanningLiveEnv(t, true)
	if _, err := mgr.Baseline().Create(baseline.ItemSpec{
		ID:              "b-rec",
		Name:            "Sleep",
		CommandTemplate: "sleep 30",
	}, "op"); err != nil {
		t.Fatal(err)
	}
	mv, err := mgr.ManeuverStore().Create(maneuver.Spec{
		ID:       "mv-rec",
		Name:     "Reconnect mv",
		Target:   maneuver.Target{IP: "127.0.0.1"},
		TotalSec: 60,
		Pattern:  maneuver.PatternConfig{Type: maneuver.PatternAllInOne},
		Timeline: []maneuver.TimelineItem{{ID: "i1", BaselineID: "b-rec", StartSec: 0, DurationSec: 30, Replicas: 1}},
		Agents:   []string{"w1"},
	}, "op")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.ProjectStore().CreateProject(project.ProjectSpec{ID: "p-rec", Name: "Original Name"}, "op"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := mgr.ProjectStore().CreateTest("p-rec", project.TestSpec{ID: "t-rec", Name: "T Rec", ManeuverID: mv.ID}, "op"); err != nil {
		t.Fatal(err)
	}

	c1, ctx1 := liveDial(t, ts, "?live=1", "alice")
	var hello map[string]any
	liveRead(t, ctx1, c1, &hello)
	liveSend(t, ctx1, c1, liveControl{Type: "live_subscribe", ID: "p1", Stream: "projects"})
	var ready1 liveReady
	liveReadType(t, ctx1, c1, "live_ready", &ready1)
	var snap1 liveSnapshot
	fetchLive(t, ts, "/api/live/projects", "alice", "", 200, &snap1)

	if _, err := mgr.StartProjectTest(context.Background(), fleet.StartProjectTestRequest{
		ProjectID:     "p-rec",
		TestID:        "t-rec",
		CreateMonitor: true,
		User:          "alice",
		LeadTime:      400 * time.Millisecond,
	}); err != nil {
		t.Fatalf("StartProjectTest: %v", err)
	}

	// Wait until c1 observes running + active lock, then close c1 to simulate disconnect during transition.
	var runningRev uint64
	for {
		var p livePatch
		liveReadType(t, ctx1, c1, "live_patch", &p)
		runningRev = p.Revision
		var meta projectsMeta
		if len(p.Meta) > 0 {
			_ = json.Unmarshal(p.Meta, &meta)
		}
		if meta.Active != nil && meta.Active.TestID == "t-rec" {
			break
		}
	}
	_ = c1.CloseNow()

	// Rename project while active, then stop test while disconnected.
	if _, err := mgr.ProjectStore().UpdateProject("p-rec", project.ProjectSpec{Name: "Renamed Engagement"}, "alice"); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.StopProjectTest(context.Background(), "p-rec", "t-rec", "alice", "done"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(80 * time.Millisecond)

	// Reconnect resuming from runningRev and verify replay brings us to terminal test + nil lock.
	c2, ctx2 := liveDial(t, ts, "?live=1", "alice")
	var hello2 map[string]any
	liveRead(t, ctx2, c2, &hello2)
	liveSend(t, ctx2, c2, liveControl{
		Type:     "live_subscribe",
		ID:       "p2",
		Stream:   "projects",
		Epoch:    snap1.Epoch,
		Revision: &runningRev,
	})
	var ready2 liveReady
	liveReadType(t, ctx2, c2, "live_ready", &ready2)
	if ready2.ReplayFrom == nil || *ready2.ReplayFrom != runningRev {
		t.Fatalf("expected replay_from=%d, got %+v", runningRev, ready2)
	}

	sawRenamed := false
	sawReleased := false
	for rev := runningRev; rev < ready2.Revision; {
		var p livePatch
		liveReadType(t, ctx2, c2, "live_patch", &p)
		rev = p.Revision
		for _, u := range p.Upserts {
			if u.Key == "p:p-rec" {
				var lp liveProject
				_ = json.Unmarshal(u.Value, &lp)
				if lp.Name == "Renamed Engagement" {
					sawRenamed = true
				}
			}
			if u.Key == "t:p-rec:t-rec" {
				var tst project.Test
				_ = json.Unmarshal(u.Value, &tst)
				if tst.Status == project.StatusCompleted {
					var meta projectsMeta
					_ = json.Unmarshal(p.Meta, &meta)
					if meta.Active != nil {
						t.Fatalf("phantom lock on replay terminal row: %+v", meta)
					}
					sawReleased = true
				}
			}
		}
	}
	if !sawRenamed || !sawReleased {
		t.Fatalf("replay missing rename (%t) or terminal lock release (%t)", sawRenamed, sawReleased)
	}
}

