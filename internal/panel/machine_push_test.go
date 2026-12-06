package panel

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/registry"
)

func TestWSEventsPermanentDeleteTombstone(t *testing.T) {
	e := newEnv(t)
	if err := e.reg.Add(registry.Machine{ID: "gone", Role: registry.RoleWorker, Removed: true}); err != nil {
		t.Fatal(err)
	}
	c, ctx := dial(t, e.wsURL("/ws/events"))
	var hello map[string]string
	if err := readJSON(ctx, c, &hello); err != nil || hello["type"] != "hello" {
		t.Fatalf("hello = %v, %v", hello, err)
	}
	if err := e.m.Delete(context.Background(), "gone"); err != nil {
		t.Fatal(err)
	}
	_, raw, err := c.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var frame map[string]any
	if err := json.Unmarshal(raw, &frame); err != nil {
		t.Fatal(err)
	}
	if len(frame) != 2 || frame["type"] != "machine_removed" || frame["on"] != "gone" {
		t.Fatalf("tombstone = %s", raw)
	}
}

func TestWSEventsWatchdogGroupUpdate(t *testing.T) {
	e := newEnv(t)
	c, ctx := dial(t, e.wsURL("/ws/events"))
	var hello map[string]string
	if err := readJSON(ctx, c, &hello); err != nil || hello["type"] != "hello" {
		t.Fatalf("hello = %v, %v", hello, err)
	}
	if status := e.call(t, "POST", "/api/machines/w1/groups", map[string]any{"groups": []string{"edge", "gpu"}}, nil); status != http.StatusOK {
		t.Fatalf("groups update status = %d", status)
	}
	var msg eventMsg
	if err := readJSON(ctx, c, &msg); err != nil {
		t.Fatal(err)
	}
	if msg.Type != "machine" || msg.Machine == nil || msg.Machine.ID != "w1" || len(msg.Machine.Groups) != 2 || msg.Machine.Groups[0] != "edge" || msg.Machine.Groups[1] != "gpu" {
		t.Fatalf("groups update frame = %+v", msg)
	}
}
