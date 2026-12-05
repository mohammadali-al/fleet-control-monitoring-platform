package fleet_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/exec"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/fleet"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/fleet/fleettest"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/registry"
)

// newDeleteEnv builds a manager with a persisted registry holding one
// decommissioned machine ("gone") and one active worker ("live").
func newDeleteEnv(t *testing.T) (*fleet.Manager, *registry.Registry, *registry.Store) {
	t.Helper()
	dir := t.TempDir()
	reg := registry.New()
	now := time.Now().UTC()
	if err := reg.Add(registry.Machine{ID: "gone", Role: registry.RoleWorker, ConnectMode: registry.ConnectModeServerDial,
		PrivateIPs: []string{"10.0.0.9"}, Provisioned: true, Removed: true, RemovedAt: &now}); err != nil {
		t.Fatal(err)
	}
	if err := reg.Add(registry.Machine{ID: "live", Role: registry.RoleWorker, ConnectMode: registry.ConnectModeServerDial,
		PrivateIPs: []string{"10.0.0.8"}, Provisioned: true}); err != nil {
		t.Fatal(err)
	}
	store := registry.NewStore(dir)
	if err := store.Save(reg); err != nil {
		t.Fatal(err)
	}
	gate, err := exec.NewGate([]byte("test-secret"), []string{`DANGER`})
	if err != nil {
		t.Fatal(err)
	}
	loop := fleettest.NewLoopback(gate)
	m, err := fleet.New(fleet.Config{Registry: reg, Gate: gate, NewLink: loop.Factory(), DataDir: dir, PollInterval: 10 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	m.Start(ctx)
	t.Cleanup(func() { cancel(); m.Close() })
	return m, reg, store
}

func TestDeleteRemovedMachinePersists(t *testing.T) {
	m, reg, store := newDeleteEnv(t)
	if err := m.Delete(context.Background(), "gone"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, ok := reg.Get("gone"); ok {
		t.Fatal("record still in the registry")
	}
	if _, ok := m.Machine("gone"); ok {
		t.Fatal("manager still reports the machine")
	}
	loaded, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := loaded.Get("gone"); ok {
		t.Fatal("record still in persisted machines.json")
	}
	if _, ok := loaded.Get("live"); !ok {
		t.Fatal("the other machine was lost from machines.json")
	}
	// A deleted machine is refused like a removed one, and a second delete is unknown.
	if err := m.Preflight("gone", "echo hi"); !errors.Is(err, fleet.ErrUnknown) {
		t.Fatalf("Preflight after delete = %v, want ErrUnknown", err)
	}
	if err := m.Delete(context.Background(), "gone"); !errors.Is(err, fleet.ErrUnknown) {
		t.Fatalf("second Delete = %v, want ErrUnknown", err)
	}
}

func TestDeleteActiveMachineRefused(t *testing.T) {
	m, reg, store := newDeleteEnv(t)
	err := m.Delete(context.Background(), "live")
	if !errors.Is(err, fleet.ErrNotDeletable) {
		t.Fatalf("Delete(active) = %v, want ErrNotDeletable", err)
	}
	if _, ok := reg.Get("live"); !ok {
		t.Fatal("active machine was deleted")
	}
	loaded, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := loaded.Get("live"); !ok {
		t.Fatal("active machine lost from machines.json")
	}
}

func TestDeleteOnlineMachineRefused(t *testing.T) {
	m, reg, _ := newDeleteEnv(t)
	if err := reg.SetOnline("gone", true); err != nil {
		t.Fatal(err)
	}
	if err := m.Delete(context.Background(), "gone"); !errors.Is(err, fleet.ErrNotDeletable) {
		t.Fatalf("Delete(online) = %v, want ErrNotDeletable", err)
	}
	if _, ok := reg.Get("gone"); !ok {
		t.Fatal("online machine was deleted")
	}
}

func TestDeleteUnknownMachine(t *testing.T) {
	m, _, _ := newDeleteEnv(t)
	if err := m.Delete(context.Background(), "nope"); !errors.Is(err, fleet.ErrUnknown) {
		t.Fatalf("Delete(unknown) = %v, want ErrUnknown", err)
	}
}
