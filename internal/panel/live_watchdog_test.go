package panel

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/channel"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/fleet"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/registry"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/watchdog"
)

func liveWatchdogDial(t *testing.T, srv *httptest.Server, user string) (*websocket.Conn, context.Context, map[string]string) {
	t.Helper()
	c, ctx := dialWithHeaders(t, "ws"+strings.TrimPrefix(srv.URL, "http")+"/ws/events?live=1", http.Header{
		"Remote-User": {user},
	})
	var hello struct {
		Type string `json:"type"`
		Live struct {
			Version int               `json:"version"`
			Streams map[string]string `json:"streams"`
			Session string            `json:"session"`
		} `json:"live"`
	}
	liveRead(t, ctx, c, &hello)
	if hello.Type != "hello" || hello.Live.Version != 1 {
		t.Fatalf("hello = %+v", hello)
	}
	return c, ctx, hello.Live.Streams
}

func liveSendErr(ctx context.Context, c *websocket.Conn, control liveControl) error {
	b, err := json.Marshal(control)
	if err != nil {
		return err
	}
	return c.Write(ctx, websocket.MessageText, b)
}

func readPatchUntil(t *testing.T, ctx context.Context, c *websocket.Conn, subID string, pred func(livePatch) bool) livePatch {
	t.Helper()
	for {
		var f livePatch
		raw := liveRead(t, ctx, c, &f)
		switch f.Type {
		case "live_patch":
			if f.ID != "" && f.Epoch != "" {
				rev := f.Revision
				_ = liveSendErr(ctx, c, liveControl{Type: "live_ack", ID: f.ID, Epoch: f.Epoch, Revision: &rev})
			}
			if f.ID == subID && pred(f) {
				return f
			}
		case "live_reset", "live_error":
			t.Fatalf("unexpected %s for %s: %s", f.Type, subID, raw)
		}
	}
}

func TestWatchdogLiveStreamsAdvertisedAndHostsProjection(t *testing.T) {
	e := newObsEnv(t, nil)
	c, ctx, streams := liveWatchdogDial(t, e.srv, "alice")
	for name, kind := range map[string]string{
		"watchdog.hosts":   "latest",
		"watchdog.events":  "append",
		"watchdog.policy":  "latest",
		"watchdog.machine": "latest",
	} {
		if streams[name] != kind {
			t.Fatalf("stream %s = %q, want %q (all=%v)", name, streams[name], kind, streams)
		}
	}

	// Subscribe to watchdog.hosts and watchdog.policy in parallel (simulating tab 1 & tab 2).
	c2, ctx2, _ := liveWatchdogDial(t, e.srv, "bob")
	liveSend(t, ctx, c, liveControl{Type: "live_subscribe", ID: "hosts", Stream: "watchdog.hosts"})
	liveSend(t, ctx, c, liveControl{Type: "live_subscribe", ID: "pol", Stream: "watchdog.policy"})
	liveSend(t, ctx2, c2, liveControl{Type: "live_subscribe", ID: "hosts2", Stream: "watchdog.hosts"})

	var readyHosts, readyPol liveReady
	liveReadType(t, ctx, c, "live_ready", &readyHosts)
	liveReadType(t, ctx, c, "live_ready", &readyPol)
	var readyHosts2 liveReady
	liveReadType(t, ctx2, c2, "live_ready", &readyHosts2)

	var snapHosts liveSnapshot
	fetchLive(t, e.srv, "/api/live/watchdog.hosts", "alice", "", 200, &snapHosts)
	if len(snapHosts.Items) != 3 {
		t.Fatalf("initial hosts = %d, want 3", len(snapHosts.Items))
	}
	var meta wdHostsMeta
	if err := json.Unmarshal(snapHosts.Meta, &meta); err != nil {
		t.Fatal(err)
	}
	if meta.Summary.Normal != 2 || meta.Summary.NotReporting != 1 {
		t.Fatalf("initial summary = %+v", meta.Summary)
	}

	// Save policy -> both policy stream and hosts stream update across tabs.
	var polSnap liveSnapshot
	fetchLive(t, e.srv, "/api/live/watchdog.policy", "alice", "", 200, &polSnap)
	var polItem map[string]any
	if err := json.Unmarshal(polSnap.Items[0].Value, &polItem); err != nil {
		t.Fatal(err)
	}
	yamlText := strings.Replace(polItem["yaml"].(string), "restarts_per_day: 3", "restarts_per_day: 5", 1)
	yamlText += "\noverrides:\n  groups:\n    edge:\n      caps:\n        restarts_per_day: 9\n"
	if code, _ := e.req("POST", "/api/watchdog/policy", map[string]string{"yaml": yamlText}, nil); code != 200 {
		t.Fatalf("POST /api/watchdog/policy = %d", code)
	}

	polPatch := readPatchUntil(t, ctx, c, "pol", func(p livePatch) bool {
		return len(p.Upserts) == 1 && strings.Contains(string(p.Upserts[0].Value), `"version":1`)
	})
	if !strings.Contains(string(polPatch.Upserts[0].Value), `"edge"`) {
		t.Fatalf("policy patch missing group edge: %s", polPatch.Upserts[0].Value)
	}

	// Policy push + ACK updates w1 host row and summary metadata on both tabs.
	ack, _ := channel.NewEnvelope(channel.TypePolicyAck, "policy", channel.PolicyAckPayload{OK: true, Version: 1})
	e.link("w1").h(context.Background(), ack)
	checkW1InForce := func(p livePatch) bool {
		for _, u := range p.Upserts {
			if u.Key == "w1" {
				var h hostState
				if json.Unmarshal(u.Value, &h) == nil && h.PolicyAcked && h.PolicyOK && h.PolicyInForc == 1 && h.RestartsX == 5 {
					return true
				}
			}
		}
		return false
	}
	p1 := readPatchUntil(t, ctx, c, "hosts", checkW1InForce)
	_ = readPatchUntil(t, ctx2, c2, "hosts2", checkW1InForce)
	if p1.Meta == nil || !strings.Contains(string(p1.Meta), `"in_force":1`) {
		t.Fatalf("hosts meta after ack = %s", p1.Meta)
	}

	// Policy refusal surfaces error without clearing previous in_force version.
	refusal, _ := channel.NewEnvelope(channel.TypePolicyAck, "policy", channel.PolicyAckPayload{OK: false, Error: "bad yaml", Version: 1})
	e.link("w1").h(context.Background(), refusal)
	readPatchUntil(t, ctx, c, "hosts", func(p livePatch) bool {
		for _, u := range p.Upserts {
			if u.Key == "w1" {
				var h hostState
				if json.Unmarshal(u.Value, &h) == nil && !h.PolicyOK && h.PolicyErr == "bad yaml" {
					return true
				}
			}
		}
		return false
	})

	// Group assignment updates w1 effective cap on watchdog.hosts.
	if code, _ := e.req("POST", "/api/machines/w1/groups", map[string]any{"groups": []string{"edge"}}, nil); code != 200 {
		t.Fatalf("POST groups = %d", code)
	}
	readPatchUntil(t, ctx, c, "hosts", func(p livePatch) bool {
		for _, u := range p.Upserts {
			if u.Key == "w1" {
				var h hostState
				if json.Unmarshal(u.Value, &h) == nil && h.RestartsX == 9 && len(h.Groups) == 1 && h.Groups[0] == "edge" {
					return true
				}
			}
		}
		return false
	})

	// Watchdog action event updates persisted ladder & restarts_today.
	now := time.Now()
	e.link("w1").h(context.Background(), wdEnvelope(t, channel.WatchdogEventPayload{
		Time: now, Kind: watchdog.EventAction, Scope: "machine", Metric: "cpu_percent", Step: "restart", Target: "service:fleet-agent.service",
	}))
	readPatchUntil(t, ctx, c, "hosts", func(p livePatch) bool {
		for _, u := range p.Upserts {
			if u.Key == "w1" {
				var h hostState
				if json.Unmarshal(u.Value, &h) == nil && h.Stage == "restart" && h.Restarts == 1 && h.Level == 3 {
					return true
				}
			}
		}
		return false
	})

	// Connection state change (online -> reconnecting -> online) updates host condition & summary.
	e.link("w1").setUp(false)
	readPatchUntil(t, ctx, c, "hosts", func(p livePatch) bool {
		for _, u := range p.Upserts {
			if u.Key == "w1" {
				var h hostState
				if json.Unmarshal(u.Value, &h) == nil && h.Connection == fleet.StateReconnecting && h.Condition == "not-reporting" {
					return true
				}
			}
		}
		return false
	})
	e.link("w1").setUp(true)
	readPatchUntil(t, ctx, c, "hosts", func(p livePatch) bool {
		for _, u := range p.Upserts {
			if u.Key == "w1" {
				var h hostState
				if json.Unmarshal(u.Value, &h) == nil && h.Connection == fleet.StateOnline && h.Condition == "normal" {
					return true
				}
			}
		}
		return false
	})

	// Reset report clears stage and restarts_today.
	e.link("w1").h(context.Background(), wdEnvelope(t, channel.WatchdogEventPayload{
		Time: now.Add(time.Second), Kind: watchdog.EventCounters, Detail: "counters reset",
	}))
	readPatchUntil(t, ctx, c, "hosts", func(p livePatch) bool {
		for _, u := range p.Upserts {
			if u.Key == "w1" {
				var h hostState
				if json.Unmarshal(u.Value, &h) == nil && h.Stage == "none" && h.Restarts == 0 && h.Level == 0 {
					return true
				}
			}
		}
		return false
	})
}

func TestWatchdogHostsOrdinaryTelemetryDoesNotRebuildHosts(t *testing.T) {
	e := newObsEnv(t, nil)
	var buildsMu sync.Mutex
	var rebuilds int

	s := &server{be: e.m, streams: newLiveRegistry(e.m.Bus)}
	base := watchdogHostsStream(s)
	origLoad := base.load
	base.load = func(scope string, keys []string) (map[string]any, error) {
		buildsMu.Lock()
		rebuilds++
		buildsMu.Unlock()
		return origLoad(scope, keys)
	}
	s.streams.register(base)
	s.streams.register(machineLiveStream(s))
	mux := http.NewServeMux()
	s.routesWS(mux)
	s.routesAPI(mux)
	ts := httptest.NewServer(mux)
	t.Cleanup(func() {
		ts.Close()
		s.streams.mu.Lock()
		defer s.streams.mu.Unlock()
		for _, p := range s.streams.scopes {
			s.streams.evict(p)
		}
	})

	c, ctx, _ := liveWatchdogDial(t, ts, "alice")
	liveSend(t, ctx, c, liveControl{Type: "live_subscribe", ID: "hosts", Stream: "watchdog.hosts"})
	var ready liveReady
	liveReadType(t, ctx, c, "live_ready", &ready)
	buildsMu.Lock()
	initialBuilds := rebuilds
	buildsMu.Unlock()

	// Send a burst of ordinary resource telemetry (EventMachine only).
	resEnv, err := channel.NewEnvelope(channel.TypeResourceState, "", channel.ResourceStatePayload{
		CPUBusyJiffiesTotal: 100,
		CPUPercent:          45.0,
		MemPercent:          42.5,
		LoadPerCPU:          0.5,
		At:                  time.Now(),
	})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 20; i++ {
		e.link("w1").h(context.Background(), resEnv)
	}
	time.Sleep(150 * time.Millisecond)

	buildsMu.Lock()
	afterTelemetry := rebuilds
	buildsMu.Unlock()
	if afterTelemetry != initialBuilds {
		t.Fatalf("watchdog.hosts rebuilt %d times on ordinary machine telemetry (want %d)", afterTelemetry, initialBuilds)
	}

	// Send a watchdog event for w1 -> only 1 host key is loaded, not a full rebuild, and a patch arrives.
	e.link("w1").h(context.Background(), wdEnvelope(t, channel.WatchdogEventPayload{
		Time: time.Now(), Kind: watchdog.EventBreach, Scope: "machine", Metric: "cpu_percent", Value: 98,
	}))
	readPatchUntil(t, ctx, c, "hosts", func(p livePatch) bool {
		return len(p.Upserts) == 1 && p.Upserts[0].Key == "w1"
	})
}

func TestWatchdogEventsStreamDuplicatesLateAndGapRecovery(t *testing.T) {
	e := newObsEnv(t, nil)
	c, ctx, _ := liveWatchdogDial(t, e.srv, "alice")
	liveSend(t, ctx, c, liveControl{Type: "live_subscribe", ID: "evs", Stream: "watchdog.events"})
	var ready liveReady
	liveReadType(t, ctx, c, "live_ready", &ready)

	t0 := time.Now().Add(-10 * time.Minute)
	ev1 := channel.WatchdogEventPayload{Time: t0.Add(5 * time.Second), Kind: watchdog.EventBreach, Scope: "machine", Metric: "cpu_percent", Value: 97}
	e.link("w1").h(context.Background(), wdEnvelope(t, ev1))
	// Duplicate delivery must be ignored.
	e.link("w1").h(context.Background(), wdEnvelope(t, ev1))

	p1 := readPatchUntil(t, ctx, c, "evs", func(p livePatch) bool { return len(p.Append) > 0 })
	if len(p1.Append) != 1 || p1.Cursor == "" || p1.Append[0].Key != p1.Cursor {
		t.Fatalf("first append patch = %+v", p1)
	}
	cursor1 := p1.Cursor

	// Late event (earlier timestamp from mon1) must still be accepted and appended with next cursor.
	evLate := channel.WatchdogEventPayload{Time: t0, Kind: watchdog.EventAction, Scope: "machine", Metric: "memory_percent", Step: "restart"}
	e.link("mon1").h(context.Background(), wdEnvelope(t, evLate))
	p2 := readPatchUntil(t, ctx, c, "evs", func(p livePatch) bool { return len(p.Append) > 0 })
	if len(p2.Append) != 1 || p2.Append[0].Key == cursor1 {
		t.Fatalf("late append patch = %+v", p2)
	}

	// Recover missed range using ?after=cursor1.
	var rec liveSnapshot
	fetchLive(t, e.srv, "/api/live/watchdog.events?after="+cursor1, "alice", "", 200, &rec)
	if len(rec.Items) != 1 || rec.Items[0].Key != p2.Cursor || rec.After != cursor1 {
		t.Fatalf("recovered snapshot = %+v", rec)
	}

	// Expired epoch / unavailable range returns 410 history_expired.
	var errBodyOut errorBody
	fetchLive(t, e.srv, "/api/live/watchdog.events?after=00000000000000000000000000000000-1", "alice", "", 410, &errBodyOut)
	if errBodyOut.Error != "history_expired" {
		t.Fatalf("expired history error = %+v", errBodyOut)
	}
}

func TestWatchdogMachineScopedStreamDeletionBurstAndDayRollover(t *testing.T) {
	e := newObsEnv(t, nil)
	if err := e.reg.Add(registry.Machine{ID: "gone", Role: registry.RoleWorker, PrivateIPs: []string{"10.0.0.9"}, Removed: true}); err != nil {
		t.Fatal(err)
	}

	// Verify day rollover clock restore.
	baseNow := time.Date(2026, 12, 7, 23, 59, 0, 0, time.Local)
	var clockMu sync.Mutex
	curNow := baseNow
	origNow := watchdogNow
	watchdogNow = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curNow
	}
	t.Cleanup(func() { watchdogNow = origNow })

	c, ctx, _ := liveWatchdogDial(t, e.srv, "alice")

	// Empty or missing scope is rejected; valid unknown machine returns present=false.
	fetchLive(t, e.srv, "/api/live/watchdog.machine", "alice", "", 400, nil)
	var missingSnap liveSnapshot
	fetchLive(t, e.srv, "/api/live/watchdog.machine?scope=no-such-host", "alice", "", 200, &missingSnap)
	var missingMeta watchdogMachineMeta
	if err := json.Unmarshal(missingSnap.Meta, &missingMeta); err != nil || missingMeta.Present {
		t.Fatalf("missing machine meta = %s (%v)", missingSnap.Meta, err)
	}

	// Machine deletion during snapshot: subscribe while "gone" exists, delete before snapshot GET.
	liveSend(t, ctx, c, liveControl{Type: "live_subscribe", ID: "gone", Stream: "watchdog.machine", Scope: "gone"})
	var goneReady liveReady
	liveReadType(t, ctx, c, "live_ready", &goneReady)
	if err := e.m.Delete(context.Background(), "gone"); err != nil {
		t.Fatal(err)
	}
	var goneSnap liveSnapshot
	fetchLive(t, e.srv, "/api/live/watchdog.machine?scope=gone", "alice", "", 200, &goneSnap)
	var goneMeta watchdogMachineMeta
	if err := json.Unmarshal(goneSnap.Meta, &goneMeta); err != nil || goneMeta.Present || len(goneSnap.Items) != 0 || goneSnap.Revision <= goneReady.Revision {
		t.Fatalf("deleted during snapshot: snap=%+v meta=%s", goneSnap, goneSnap.Meta)
	}

	// Subscribe to worker w1 and verify machine + watchdog + server_version + telemetry burst + day rollover.
	liveSend(t, ctx, c, liveControl{Type: "live_subscribe", ID: "w1", Stream: "watchdog.machine", Scope: "w1"})
	var w1Ready liveReady
	liveReadType(t, ctx, c, "live_ready", &w1Ready)
	var w1Snap liveSnapshot
	fetchLive(t, e.srv, "/api/live/watchdog.machine?scope=w1", "alice", "", 200, &w1Snap)
	var w1Meta watchdogMachineMeta
	if err := json.Unmarshal(w1Snap.Meta, &w1Meta); err != nil || !w1Meta.Present || w1Meta.ServerVersion == "" || len(w1Snap.Items) != 2 {
		t.Fatalf("w1 initial snapshot = %+v meta=%s", w1Snap, w1Snap.Meta)
	}

	// Flood ordinary telemetry (EventMachine) while sending a watchdog restart event and policy ack.
	for i := 0; i < 15; i++ {
		resEnv, _ := channel.NewEnvelope(channel.TypeResourceState, "", channel.ResourceStatePayload{
			CPUBusyJiffiesTotal: uint64(100 + i),
			CPUPercent:          float64(20 + i),
			MemPercent:          float64(30 + i),
			At:                  baseNow.Add(time.Duration(i) * time.Millisecond),
		})
		e.link("w1").h(context.Background(), resEnv)
	}
	e.link("w1").h(context.Background(), wdEnvelope(t, channel.WatchdogEventPayload{
		Time: baseNow, Kind: watchdog.EventAction, Scope: "machine", Metric: "cpu_percent", Step: "restart", Target: "service:fleet-agent.service",
	}))
	ack, _ := channel.NewEnvelope(channel.TypePolicyAck, "policy", channel.PolicyAckPayload{OK: true, Version: 4})
	e.link("w1").h(context.Background(), ack)

	readPatchUntil(t, ctx, c, "w1", func(p livePatch) bool {
		for _, u := range p.Upserts {
			if u.Key == "watchdog" {
				var h hostState
				if json.Unmarshal(u.Value, &h) == nil && h.Restarts == 1 && h.PolicyAcked && h.PolicyInForc == 4 && h.Stage == "restart" {
					return true
				}
			}
		}
		return false
	})

	// Advance clock past midnight and trigger day rollover dirty signal.
	clockMu.Lock()
	curNow = baseNow.Add(5 * time.Minute) // next calendar day 00:04
	clockMu.Unlock()
	e.m.Bus().MarkDirty(fleet.EventWatchdogDay, "")
	readPatchUntil(t, ctx, c, "w1", func(p livePatch) bool {
		for _, u := range p.Upserts {
			if u.Key == "watchdog" {
				var h hostState
				if json.Unmarshal(u.Value, &h) == nil && h.Restarts == 0 && h.Stage == "restart" {
					return true
				}
			}
		}
		return false
	})

	// Also verify watchdog.hosts reflects day rollover = 0 restarts.
	liveSend(t, ctx, c, liveControl{Type: "live_subscribe", ID: "hosts", Stream: "watchdog.hosts"})
	var hostsReady liveReady
	liveReadType(t, ctx, c, "live_ready", &hostsReady)
	var hostsSnap liveSnapshot
	fetchLive(t, e.srv, "/api/live/watchdog.hosts", "alice", "", 200, &hostsSnap)
	for _, it := range hostsSnap.Items {
		if it.Key == "w1" {
			var h hostState
			if json.Unmarshal(it.Value, &h) != nil || h.Restarts != 0 {
				t.Fatalf("hosts w1 after day rollover = %s", it.Value)
			}
		}
	}
	_ = fmt.Sprintf("verified")
}

func TestWatchdogLiveNoObserveUnavailableAndBoundedEvents(t *testing.T) {
	// Manager without Observe -> watchdog.hosts/events/policy return 503 source_unavailable,
	// while watchdog.machine still serves machine + server_version with no watchdog field.
	eNoObs := newEnv(t)
	c, ctx, _ := liveWatchdogDial(t, eNoObs.srv, "alice")
	liveSend(t, ctx, c, liveControl{Type: "live_subscribe", ID: "hosts", Stream: "watchdog.hosts"})
	var errFrame liveErrorFrame
	liveReadType(t, ctx, c, "live_error", &errFrame)
	if errFrame.Status != 503 || errFrame.Reason != "source_unavailable" {
		t.Fatalf("no-observe watchdog.hosts = %+v", errFrame)
	}
	fetchLive(t, eNoObs.srv, "/api/live/watchdog.events", "alice", "", 503, nil)
	fetchLive(t, eNoObs.srv, "/api/live/watchdog.policy", "alice", "", 503, nil)
	var mSnap liveSnapshot
	fetchLive(t, eNoObs.srv, "/api/live/watchdog.machine?scope=w1", "alice", "", 200, &mSnap)
	if len(mSnap.Items) != 1 || mSnap.Items[0].Key != "machine" {
		t.Fatalf("no-observe watchdog.machine items = %+v", mSnap.Items)
	}

	// Bounded recent events (> defaultEventLimit = 100) keeps newest 100 by Time.
	e := newObsEnv(t, nil)
	base := time.Now().Add(-5 * time.Minute)
	for i := 0; i < 120; i++ {
		e.link("w1").h(context.Background(), wdEnvelope(t, channel.WatchdogEventPayload{
			Time:   base.Add(time.Duration(i) * time.Second),
			Kind:   watchdog.EventBreach,
			Scope:  "machine",
			Metric: "cpu_percent",
			Value:  float64(i),
		}))
	}
	var evSnap liveSnapshot
	fetchLive(t, e.srv, "/api/live/watchdog.events", "alice", "", 200, &evSnap)
	if len(evSnap.Items) != defaultEventLimit {
		t.Fatalf("watchdog.events baseline len = %d, want %d", len(evSnap.Items), defaultEventLimit)
	}
	var firstEv, lastEv fleet.WatchdogEvent
	if err := json.Unmarshal(evSnap.Items[0].Value, &firstEv); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(evSnap.Items[len(evSnap.Items)-1].Value, &lastEv); err != nil {
		t.Fatal(err)
	}
	if firstEv.Value != 20 || lastEv.Value != 119 || evSnap.Cursor != evSnap.Items[len(evSnap.Items)-1].Key {
		t.Fatalf("bounded baseline range = %.0f..%.0f cursor=%s", firstEv.Value, lastEv.Value, evSnap.Cursor)
	}
}
