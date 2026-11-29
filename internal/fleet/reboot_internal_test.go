package fleet

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/channel"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/exec"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/registry"
)

// rbLink is a controllable link: it can go offline, and it answers
// service-control envelopes like an agent would (reply decides how).
type rbLink struct {
	h      channel.Handler
	mu     sync.Mutex
	online bool
	sent   []channel.Envelope
	reply  func(req channel.ServiceControlPayload) channel.ServiceControlResultPayload
}

func (l *rbLink) Send(ctx context.Context, env channel.Envelope) error {
	l.mu.Lock()
	l.sent = append(l.sent, env)
	reply := l.reply
	l.mu.Unlock()
	if env.Type == channel.TypeServiceControl && reply != nil {
		var req channel.ServiceControlPayload
		_ = json.Unmarshal(env.Payload, &req)
		res := reply(req)
		out, _ := channel.NewEnvelope(channel.TypeServiceControlResult, env.ID, res)
		go l.h(ctx, out)
	}
	return nil
}
func (l *rbLink) Run(ctx context.Context) error { <-ctx.Done(); return nil }
func (l *rbLink) Online() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.online
}
func (l *rbLink) setOnline(v bool) {
	l.mu.Lock()
	l.online = v
	l.mu.Unlock()
}
func (l *rbLink) rebootRequests() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, e := range l.sent {
		if e.Type != channel.TypeServiceControl {
			continue
		}
		var req channel.ServiceControlPayload
		_ = json.Unmarshal(e.Payload, &req)
		if req.Action == channel.ServiceActionReboot {
			n++
		}
	}
	return n
}

type testClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *testClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}
func (c *testClock) advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func newRebootManager(t *testing.T) (*Manager, context.Context, *rbLink, *testClock) {
	t.Helper()
	reg := registry.New()
	for _, mc := range []registry.Machine{
		{ID: "w1", Role: registry.RoleWorker, ConnectMode: registry.ConnectModeServerDial, PrivateIPs: []string{"10.0.0.1"}, Provisioned: true},
		{ID: "off1", Role: registry.RoleWorker, ConnectMode: registry.ConnectModeServerDial, PrivateIPs: []string{"10.0.0.2"}, Provisioned: true},
	} {
		if err := reg.Add(mc); err != nil {
			t.Fatal(err)
		}
	}
	gate, err := exec.NewGate([]byte("sec"), nil)
	if err != nil {
		t.Fatal(err)
	}
	link := &rbLink{online: true, reply: func(req channel.ServiceControlPayload) channel.ServiceControlResultPayload {
		return channel.ServiceControlResultPayload{Action: req.Action, OK: true, State: "rebooting"}
	}}
	off := &rbLink{}
	m, err := New(Config{
		Registry: reg,
		Gate:     gate,
		NewLink: func(mc registry.Machine, h channel.Handler) (Link, error) {
			if mc.ID == "off1" {
				off.h = h
				return off, nil
			}
			link.h = h
			return link, nil
		},
		PollInterval: 5 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	clk := &testClock{t: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)}
	m.rbNow = clk.now
	ctx, cancel := context.WithCancel(context.Background())
	m.Start(ctx)
	t.Cleanup(func() { cancel(); m.Close() })
	waitFor(t, "w1 online", func() bool {
		i, _ := m.Machine("w1")
		return i.State == StateOnline
	})
	return m, ctx, link, clk
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func rebootOf(m *Manager, id string) *RebootState {
	i, _ := m.Machine(id)
	return i.Reboot
}

func TestRebootHostGuards(t *testing.T) {
	m, ctx, link, _ := newRebootManager(t)

	if _, err := m.RebootHost(ctx, "w1", "", false); !errors.Is(err, ErrBadRequest) {
		t.Errorf("empty confirm = %v, want ErrBadRequest", err)
	}
	if _, err := m.RebootHost(ctx, "w1", "w2", false); !errors.Is(err, ErrBadRequest) {
		t.Errorf("wrong confirm = %v, want ErrBadRequest", err)
	}
	if _, err := m.RebootHost(ctx, "missing", "missing", false); !errors.Is(err, ErrUnknown) {
		t.Errorf("unknown machine = %v, want ErrUnknown", err)
	}
	if _, err := m.RebootHost(ctx, "off1", "off1", false); !errors.Is(err, ErrOffline) {
		t.Errorf("offline machine = %v, want ErrOffline", err)
	}

	// Refused during an agent self-update.
	m.setUpdateState("w1", AgentUpdateState{RequestID: "r1", TargetVersion: "2.0.0", Status: "downloading", UpdatedAt: time.Now()})
	if _, err := m.RebootHost(ctx, "w1", "w1", true); !errors.Is(err, ErrBusy) || !strings.Contains(err.Error(), "update") {
		t.Errorf("reboot during update = %v, want ErrBusy (update)", err)
	}
	m.setUpdateState("w1", AgentUpdateState{RequestID: "r1", TargetVersion: "2.0.0", Status: "failed", UpdatedAt: time.Now()})

	// Refused while commands are queued/running unless forced.
	m.mu.Lock()
	q := m.nodes["w1"].q
	m.mu.Unlock()
	if _, err := q.Submit(exec.RunPayload{Command: "sleep 100"}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.RebootHost(ctx, "w1", "w1", false); !errors.Is(err, ErrBusy) || !strings.Contains(err.Error(), "force") {
		t.Errorf("busy host without force = %v, want ErrBusy (force)", err)
	}
	if n := link.rebootRequests(); n != 0 {
		t.Fatalf("guards leaked %d reboot requests to the agent", n)
	}
	out, err := m.RebootHost(ctx, "w1", "w1", true)
	if err != nil || out.Status != RebootRebooting {
		t.Fatalf("forced reboot = (%+v, %v), want rebooting", out, err)
	}
	if n := link.rebootRequests(); n != 1 {
		t.Fatalf("agent received %d reboot requests, want 1", n)
	}
	if st := rebootOf(m, "w1"); st == nil || st.Status != RebootRebooting {
		t.Errorf("MachineInfo.Reboot = %+v, want rebooting", st)
	}
	// A reboot must not mark the machine Stopped.
	if mc, _ := m.cfg.Registry.Get("w1"); mc.Stopped {
		t.Error("reboot set Stopped")
	}
}

func TestRebootHostCooldownAndAgentRefusal(t *testing.T) {
	m, ctx, link, clk := newRebootManager(t)

	// Agent refuses (not root): error returned verbatim, no reboot state kept,
	// and the slot is released so the operator can retry after fixing it.
	link.mu.Lock()
	link.reply = func(req channel.ServiceControlPayload) channel.ServiceControlResultPayload {
		return channel.ServiceControlResultPayload{Action: req.Action, Error: "host reboot refused: the agent is not running as root"}
	}
	link.mu.Unlock()
	if _, err := m.RebootHost(ctx, "w1", "w1", false); err == nil || !strings.Contains(err.Error(), "not running as root") {
		t.Fatalf("refused reboot = %v, want the agent's message", err)
	}
	if st := rebootOf(m, "w1"); st != nil {
		t.Errorf("reboot state kept after refusal: %+v", st)
	}

	// Old agent: unknown action maps to a clear bad-request.
	link.mu.Lock()
	link.reply = func(req channel.ServiceControlPayload) channel.ServiceControlResultPayload {
		return channel.ServiceControlResultPayload{Action: req.Action, Error: `unknown service-control action "reboot"`}
	}
	link.mu.Unlock()
	if _, err := m.RebootHost(ctx, "w1", "w1", false); !errors.Is(err, ErrBadRequest) || !strings.Contains(err.Error(), "too old") {
		t.Fatalf("old agent = %v, want ErrBadRequest (too old)", err)
	}

	link.mu.Lock()
	link.reply = func(req channel.ServiceControlPayload) channel.ServiceControlResultPayload {
		return channel.ServiceControlResultPayload{Action: req.Action, OK: true, State: "rebooting"}
	}
	link.mu.Unlock()
	if _, err := m.RebootHost(ctx, "w1", "w1", false); err != nil {
		t.Fatalf("reboot: %v", err)
	}
	// Second request inside the cooldown is refused.
	if _, err := m.RebootHost(ctx, "w1", "w1", false); !errors.Is(err, ErrBusy) || !strings.Contains(err.Error(), "already in progress") {
		t.Fatalf("second reboot = %v, want ErrBusy (already in progress)", err)
	}
	// After the cooldown another one is allowed again.
	clk.advance(rebootCooldown + time.Second)
	if _, err := m.RebootHost(ctx, "w1", "w1", false); err != nil {
		t.Fatalf("reboot after cooldown: %v", err)
	}
}

func TestRebootLifecycleOfflineThenBackClears(t *testing.T) {
	m, ctx, link, _ := newRebootManager(t)
	sub := m.Bus().Subscribe(func(ev Event) bool { return ev.Kind == EventMachine && ev.Machine == "w1" })
	defer sub.Close()
	if _, err := m.RebootHost(ctx, "w1", "w1", false); err != nil {
		t.Fatal(err)
	}
	link.setOnline(false)
	waitFor(t, "offline observed", func() bool {
		i, _ := m.Machine("w1")
		return i.State != StateOnline && i.Reboot != nil && i.Reboot.Status == RebootRebooting
	})
	link.setOnline(true)
	waitFor(t, "reboot state cleared after reconnect", func() bool {
		i, _ := m.Machine("w1")
		return i.State == StateOnline && i.Reboot == nil
	})
}

func TestRebootNotObservedAndOverdue(t *testing.T) {
	m, ctx, link, clk := newRebootManager(t)
	if _, err := m.RebootHost(ctx, "w1", "w1", false); err != nil {
		t.Fatal(err)
	}
	// Still online well past 3 minutes: the host never went down.
	clk.advance(rebootNotObserved + time.Second)
	waitFor(t, "not_observed", func() bool {
		st := rebootOf(m, "w1")
		return st != nil && st.Status == RebootNotObserved
	})
	// ... and the entry is eventually forgotten.
	clk.advance(rebootForget)
	waitFor(t, "forgotten", func() bool { return rebootOf(m, "w1") == nil })

	// A host that goes offline and does not return: overdue after 10 minutes.
	clk.advance(rebootCooldown)
	if _, err := m.RebootHost(ctx, "w1", "w1", false); err != nil {
		t.Fatal(err)
	}
	link.setOnline(false)
	waitFor(t, "offline seen", func() bool {
		i, _ := m.Machine("w1")
		return i.State != StateOnline
	})
	clk.advance(rebootOverdue + time.Second)
	waitFor(t, "overdue", func() bool {
		st := rebootOf(m, "w1")
		return st != nil && st.Status == RebootOverdue
	})
	// It still clears when the agent finally returns.
	link.setOnline(true)
	waitFor(t, "cleared on return", func() bool { return rebootOf(m, "w1") == nil })
}
