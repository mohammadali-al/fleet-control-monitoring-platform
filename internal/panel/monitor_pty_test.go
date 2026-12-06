package panel

import (
	"net/http"
	"testing"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/fleet"
)

// A running interactive PTY shell must not appear in the monitor live
// command overlay, while a one-shot command still does.
func TestMonitorLiveOmitsPTYShells(t *testing.T) {
	e := newEnv(t)
	o, err := fleet.OpenObserve(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	e.m.SetObserve(o)
	var sub submitResponse
	if st := e.call(t, "POST", "/api/commands", map[string]any{"machines": []string{"w1"}, "command": "echo oneshot-fixture"}, &sub); st != http.StatusAccepted {
		t.Fatalf("submit = %d", st)
	}
	oneshot := sub.Results[0].Session

	var live struct {
		Commands []monCommand `json:"commands"`
	}
	eventually(t, "one-shot on overlay", func() bool {
		live.Commands = nil
		e.call(t, "GET", "/api/monitor/live?window=60", nil, &live)
		for _, mc := range live.Commands {
			if mc.Session == oneshot {
				return true
			}
		}
		return false
	})
	// Open the shell after the one-shot has run; the shell stays running.
	c, ctx := dial(t, e.wsURL("/ws/shell?machine=w1&cols=80&rows=24"))
	waitShellRunning(t, ctx, c)

	var shells commandsResponse
	e.call(t, "GET", "/api/commands?mode=pty&active=1", nil, &shells)
	if len(shells.Commands) != 1 {
		t.Fatalf("open shells = %+v, want 1", shells.Commands)
	}

	live.Commands = nil
	e.call(t, "GET", "/api/monitor/live?window=60", nil, &live)
	found := false
	for _, mc := range live.Commands {
		if mc.Session == oneshot {
			found = true
		}
	}
	if !found {
		t.Errorf("one-shot missing from overlay with shell open: %+v", live.Commands)
	}
	for _, mc := range live.Commands {
		if mc.Mode == "pty" || mc.Session == shells.Commands[0].Session {
			t.Errorf("pty shell leaked into overlay: %+v", mc)
		}
	}
}
