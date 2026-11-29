package agent_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/agent"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/capture"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/channel"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/exec"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/fleet"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/fleet/fleettest"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/registry"
)

// rebootController is a ServiceController that can also reboot its host (the
// optional agent.HostRebooter). It records calls; nothing is ever rebooted.
type rebootController struct {
	fakeServiceController
	rmu       sync.Mutex
	canErr    error
	reboots   int
	rebootErr error
}

func (r *rebootController) CanReboot() error { return r.canErr }
func (r *rebootController) Reboot(context.Context) error {
	r.rmu.Lock()
	defer r.rmu.Unlock()
	r.reboots++
	return r.rebootErr
}
func (r *rebootController) rebootCount() int {
	r.rmu.Lock()
	defer r.rmu.Unlock()
	return r.reboots
}

func TestHostRebootDispatchMonitorAndWorker(t *testing.T) {
	restore := agent.SetRebootDelayForTest(20 * time.Millisecond)
	t.Cleanup(restore)

	mt, err := fleettest.NewMTLS()
	if err != nil {
		t.Fatal(err)
	}
	monCtrl := &rebootController{fakeServiceController: fakeServiceController{state: "running"}}
	mon, err := mt.StartMonitor("mon1", agent.MonitorConfig{ServiceController: monCtrl, Logger: quiet()})
	if err != nil {
		t.Fatalf("StartMonitor: %v", err)
	}
	t.Cleanup(func() { _ = mon.Stop() })

	wrkCtrl := &rebootController{fakeServiceController: fakeServiceController{state: "running"}}
	wrk, err := mt.StartAgent("w1", agent.Config{
		DataDir: t.TempDir(),
		CaptureFactory: func(context.Context, capture.Config) (agent.Capturer, error) {
			return nil, agent.ErrCaptureUnavailable
		},
		Logger: quiet(),
	})
	if err != nil {
		t.Fatalf("StartAgent: %v", err)
	}
	wrk.SetServiceController(wrkCtrl)
	t.Cleanup(func() { _ = wrk.Stop() })

	// An old-style controller (no HostRebooter) on a third monitor.
	plain := &fakeServiceController{state: "running"}
	old, err := mt.StartMonitor("mon2", agent.MonitorConfig{ServiceController: plain, Logger: quiet()})
	if err != nil {
		t.Fatalf("StartMonitor mon2: %v", err)
	}
	t.Cleanup(func() { _ = old.Stop() })

	reg := registry.New()
	for _, mc := range []registry.Machine{
		{ID: "mon1", Role: registry.RoleMonitor, ConnectMode: registry.ConnectModeServerDial, PrivateIPs: []string{"127.0.0.1"}, Provisioned: true},
		{ID: "w1", Role: registry.RoleWorker, ConnectMode: registry.ConnectModeServerDial, PrivateIPs: []string{"127.0.0.1"}, Provisioned: true},
		{ID: "mon2", Role: registry.RoleMonitor, ConnectMode: registry.ConnectModeServerDial, PrivateIPs: []string{"127.0.0.1"}, Provisioned: true},
	} {
		if err := reg.Add(mc); err != nil {
			t.Fatal(err)
		}
	}
	gate, err := exec.NewGate([]byte("test-secret"), nil)
	if err != nil {
		t.Fatal(err)
	}
	mgr, err := fleet.New(fleet.Config{Registry: reg, Gate: gate, NewLink: mt.Factory(), PollInterval: 10 * time.Millisecond, Logger: quiet()})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	mgr.Start(ctx)
	t.Cleanup(func() { cancel(); mgr.Close() })
	eventually(t, "agents online", func() bool {
		a, _ := mgr.Machine("mon1")
		b, _ := mgr.Machine("w1")
		return a.State == fleet.StateOnline && b.State == fleet.StateOnline
	})

	// The agent acknowledges first, then runs the host command.
	for _, tc := range []struct {
		id   string
		ctrl *rebootController
	}{{"mon1", monCtrl}, {"w1", wrkCtrl}} {
		out, err := mgr.RebootHost(ctx, tc.id, tc.id, false)
		if err != nil || out.Status != fleet.RebootRebooting {
			t.Fatalf("RebootHost(%s) = (%+v, %v), want rebooting", tc.id, out, err)
		}
		eventually(t, tc.id+" host reboot command run", func() bool { return tc.ctrl.rebootCount() == 1 })
		if acts, _ := tc.ctrl.snapshot(); len(acts) != 0 {
			t.Errorf("%s: reboot touched the service controller: %v", tc.id, acts)
		}
		if mc, _ := reg.Get(tc.id); mc.Stopped {
			t.Errorf("%s: reboot set Stopped", tc.id)
		}
	}

	// Preflight refusal: the agent's reason comes back, the host command never
	// runs. (ServiceControl is used directly: it has no RebootHost cooldown.)
	monCtrl.canErr = errors.New("host reboot refused: the agent is not running as root")
	if _, err := mgr.ServiceControl(ctx, "mon1", channel.ServiceActionReboot); err == nil || !strings.Contains(err.Error(), "not running as root") {
		t.Fatalf("refused reboot = %v, want the preflight message", err)
	}
	time.Sleep(80 * time.Millisecond)
	if n := monCtrl.rebootCount(); n != 1 {
		t.Errorf("host command ran after a refused preflight (count %d)", n)
	}

	// A controller without HostRebooter says it is unsupported.
	eventually(t, "mon2 online", func() bool {
		c, _ := mgr.Machine("mon2")
		return c.State == fleet.StateOnline
	})
	if _, err := mgr.ServiceControl(ctx, "mon2", channel.ServiceActionReboot); err == nil || !strings.Contains(err.Error(), "not supported") {
		t.Fatalf("plain controller reboot = %v, want not supported", err)
	}
}
