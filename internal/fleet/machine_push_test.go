package fleet

import (
	"context"
	"testing"
	"time"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/channel"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/exec"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/registry"
)

func newPushManager(t *testing.T) *Manager {
	t.Helper()
	reg := registry.New()
	if err := reg.Add(registry.Machine{ID: "w1", Role: registry.RoleWorker, Provisioned: true}); err != nil {
		t.Fatal(err)
	}
	gate, err := exec.NewGate([]byte("fixture-secret"), nil)
	if err != nil {
		t.Fatal(err)
	}
	m, err := New(Config{Registry: reg, Gate: gate})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func nextPush(t *testing.T, sub *Subscription) Event {
	t.Helper()
	select {
	case ev := <-sub.C:
		return ev
	case <-time.After(5 * time.Second):
		t.Fatal("missing bus event")
		return Event{}
	}
}

func noPush(t *testing.T, sub *Subscription) {
	t.Helper()
	select {
	case ev := <-sub.C:
		t.Fatalf("unexpected bus event: %+v", ev)
	default:
	}
}

func TestMachinePushCommandCounts(t *testing.T) {
	m := newPushManager(t)
	// Hold dispatch until the queued snapshot has been checked. The sender
	// records envelopes only; no agent, process or PTY is started.
	sent := make(chan channel.Envelope, 1)
	q := exec.NewQueue("w1", senderFunc(func(ctx context.Context, env channel.Envelope) error {
		select {
		case sent <- env:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}), func(ev exec.Event) { m.onExec("w1", ev) })
	m.nodes["w1"] = &node{id: "w1", q: q, online: true}
	sub := m.Bus().Subscribe(nil)
	defer sub.Close()
	assertTransition := func(kind string, running, queued int) {
		t.Helper()
		ev := nextPush(t, sub)
		if ev.Kind != EventExec || ev.Machine != "w1" || ev.Exec == nil || ev.Exec.Kind != kind {
			t.Fatalf("command event = %+v, want %s", ev, kind)
		}
		ev = nextPush(t, sub)
		if ev.Kind != EventMachine || ev.Machine != "w1" || ev.Info == nil || ev.Info.Running != running || ev.Info.Queued != queued {
			t.Fatalf("%s snapshot = %+v, want running=%d queued=%d", kind, ev.Info, running, queued)
		}
	}
	id, err := m.Submit(SubmitRequest{Machine: "w1", Command: "fixture-command"})
	if err != nil {
		t.Fatal(err)
	}
	assertTransition(exec.EventQueued, 0, 1)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); q.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	select {
	case env := <-sent:
		if env.Type != channel.TypeRun {
			t.Fatalf("dispatch = %s", env.Type)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("command was not dispatched")
	}
	handle := func(kind string, payload any) {
		t.Helper()
		env, err := channel.NewEnvelope(kind, id, payload)
		if err != nil {
			t.Fatal(err)
		}
		q.Handle(ctx, env)
	}
	handle(channel.TypeState, exec.StatePayload{SessionID: id, State: exec.StateRunning})
	assertTransition(exec.EventRunning, 1, 0)
	for _, kind := range []string{exec.EventChunk, exec.EventRefused} {
		m.onExec("w1", exec.Event{Kind: kind, SessionID: id})
		if ev := nextPush(t, sub); ev.Kind != EventExec || ev.Exec.Kind != kind {
			t.Fatalf("event = %+v, want %s", ev, kind)
		}
		noPush(t, sub)
	}
	handle(channel.TypeExit, exec.ExitPayload{SessionID: id, Reason: exec.ReasonExited})
	assertTransition(exec.EventExited, 0, 0)
}

func TestMachinePushWatchdogChangeDeduplicated(t *testing.T) {
	m := newPushManager(t)
	sub := m.Bus().Subscribe(func(ev Event) bool { return ev.Kind == EventMachine })
	defer sub.Close()
	n := &node{id: "w1"}
	p := channel.WatchdogEventPayload{Time: time.Now(), Kind: "action", Scope: "machine", Metric: "cpu_percent", Step: "restart"}
	env, err := channel.NewEnvelope(channel.TypeWatchdogEv, "", p)
	if err != nil {
		t.Fatal(err)
	}
	m.handleWatchdogEvent(n, env)
	ev := nextPush(t, sub)
	if ev.Machine != "w1" || ev.Info == nil || ev.Info.WatchdogState == nil || ev.Info.WatchdogState.RestartsToday != 1 {
		t.Fatalf("watchdog snapshot = %+v", ev.Info)
	}
	m.handleWatchdogEvent(n, env)
	noPush(t, sub)
	// Also exercise the registry LastEvent guard after the in-memory event
	// history has been cleared (as on a server restart).
	m.wd = map[string]*wdState{}
	m.handleWatchdogEvent(n, env)
	noPush(t, sub)
}

func TestMachinePushPermanentDelete(t *testing.T) {
	m := newPushManager(t)
	if err := m.cfg.Registry.Update("w1", func(mc *registry.Machine) { mc.Removed = true }); err != nil {
		t.Fatal(err)
	}
	sub := m.Bus().Subscribe(nil)
	defer sub.Close()
	if err := m.Delete(context.Background(), "w1"); err != nil {
		t.Fatal(err)
	}
	ev := nextPush(t, sub)
	if ev.Kind != EventMachineRemoved || ev.Machine != "w1" || ev.Info != nil {
		t.Fatalf("delete event = %+v", ev)
	}
	if _, ok := m.Machine("w1"); ok {
		t.Fatal("deleted machine still exists")
	}
	m.PublishMachine("w1")
	noPush(t, sub)
}
