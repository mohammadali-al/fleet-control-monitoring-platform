package main

import (
	"context"
	"testing"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/registry"
)

func TestNewEnrollWiresPublishMachine(t *testing.T) {
	h := newHost(t)
	if err := h.reg.Add(registry.Machine{ID: "fixture-worker", Role: registry.RoleWorker, EnrolledVia: registry.EnrolledToken, Provisioned: true}); err != nil {
		t.Fatal(err)
	}
	svc, err := newEnroll(serverCfg(), t.TempDir(), h, quiet())
	if err != nil {
		t.Fatal(err)
	}
	// fakeHost uses the runner fallback, which must also publish the retained
	// Stopped mutation after its simulated remote command succeeds.
	if err := svc.Stop(context.Background(), "fixture-worker"); err != nil {
		t.Fatal(err)
	}
	if err := svc.Detach(context.Background(), "fixture-worker"); err != nil {
		t.Fatal(err)
	}
	if len(h.published) != 2 || h.published[0] != "fixture-worker" || h.published[1] != "fixture-worker" {
		t.Fatalf("published ids = %v", h.published)
	}
}
