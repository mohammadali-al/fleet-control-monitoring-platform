package panel

import (
	"net/http"
	"testing"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/fleet"
)

func TestCommandShotID(t *testing.T) {
	e := newEnv(t)
	e.loop.SetOnline("w2", true)
	e.waitState(t, "w2", fleet.StateOnline)

	submit := func(machines ...string) []string {
		var out submitResponse
		if st := e.call(t, "POST", "/api/commands", map[string]any{"machines": machines, "command": "true"}, &out); st != http.StatusAccepted || len(out.Results) != len(machines) {
			t.Fatalf("submit = %d %+v", st, out)
		}
		var ids []string
		for _, r := range out.Results {
			ids = append(ids, r.Session)
		}
		return ids
	}
	shotOf := map[string]string{}
	for _, c := range e.m.Commands() {
		shotOf[c.Session] = c.Shot
	}
	refresh := func() {
		for _, c := range e.m.Commands() {
			shotOf[c.Session] = c.Shot
		}
	}
	a := submit("w1", "w2")
	b := submit("w1", "w2")
	refresh()
	if shotOf[a[0]] == "" || shotOf[a[0]] != shotOf[a[1]] {
		t.Errorf("one submit: shots %q vs %q, want equal non-empty", shotOf[a[0]], shotOf[a[1]])
	}
	if shotOf[b[0]] != shotOf[b[1]] || shotOf[b[0]] == shotOf[a[0]] {
		t.Errorf("second submit shot %q must be shared within itself and differ from %q", shotOf[b[0]], shotOf[a[0]])
	}
	// A direct (non-panel) submit and a shell carry no shot.
	id, err := e.m.Submit(fleet.SubmitRequest{Machine: "w1", Command: "true"})
	if err != nil {
		t.Fatal(err)
	}
	sh, err := e.m.OpenShell(fleet.ShellRequest{Machine: "w1"})
	if err != nil {
		t.Fatal(err)
	}
	refresh()
	if s, ok := shotOf[id]; !ok || s != "" {
		t.Errorf("non-shot command shot = %q (present %v), want empty", s, ok)
	}
	if s, ok := shotOf[sh]; !ok || s != "" {
		t.Errorf("shell shot = %q (present %v), want empty", s, ok)
	}
}
