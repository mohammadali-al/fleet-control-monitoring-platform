package fleet_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/channel"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/fleet"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/registry"
)

func sendUpdateResultTarget(t *testing.T, ctx context.Context, l *recLink, reqID, status, target, errMsg string) {
	t.Helper()
	l.h(ctx, channel.Envelope{
		Type: channel.TypeAgentUpdateResult,
		ID:   reqID,
		Payload: mustJSON(t, channel.AgentUpdateResultPayload{
			TargetVersion: target, Status: status, Error: errMsg, At: time.Now().UTC(),
		}),
	})
}

func sendAgentVersion(t *testing.T, ctx context.Context, l *recLink, ver string) {
	t.Helper()
	l.h(ctx, envOf(t, channel.TypeAgentVersion, channel.AgentVersionPayload{Version: ver, OS: "linux", Arch: "amd64"}))
}

func updateOf(m *fleet.Manager, id string) *fleet.AgentUpdateState {
	info, _ := m.Machine(id)
	return info.Update
}

func TestCancelAgentUpdateClearsStateAndAllowsRepush(t *testing.T) {
	for _, status := range []string{"requested", channel.AgentUpdateDownloading, channel.AgentUpdateApplying, channel.AgentUpdateFailed} {
		t.Run(status, func(t *testing.T) {
			m, ctx, links := newStallManager(t, time.Hour)
			out, err := m.UpdateAgent(ctx, "w1")
			if err != nil || out.Status != "dispatched" {
				t.Fatalf("UpdateAgent = (%+v, %v)", out, err)
			}
			if status != "requested" {
				sendUpdateResultTarget(t, ctx, links["w1"], out.RequestID, status, "2.0.0", "boom")
				eventually(t, "state "+status, func() bool {
					u := updateOf(m, "w1")
					return u != nil && u.Status == status
				})
			}
			sub := m.Bus().Subscribe(func(ev fleet.Event) bool {
				return ev.Kind == fleet.EventMachine && ev.Machine == "w1"
			})
			defer sub.Close()

			c, err := m.CancelAgentUpdate("w1")
			if err != nil || c.Status != "canceled" || c.PreviousStatus != status || c.RequestID != out.RequestID {
				t.Fatalf("CancelAgentUpdate = (%+v, %v), want canceled from %s", c, err, status)
			}
			if u := updateOf(m, "w1"); u != nil {
				t.Fatalf("state after cancel = %+v, want nil", u)
			}
			select {
			case <-sub.C:
			case <-time.After(2 * time.Second):
				t.Fatal("no machine event published after cancel")
			}

			// Immediately re-pushable, with a fresh request id.
			again, err := m.UpdateAgent(ctx, "w1")
			if err != nil || again.Status != "dispatched" || again.RequestID == out.RequestID {
				t.Fatalf("re-push after cancel = (%+v, %v)", again, err)
			}
			if u := updateOf(m, "w1"); u == nil || u.Status != "requested" || u.RequestID != again.RequestID {
				t.Fatalf("state after re-push = %+v", u)
			}
		})
	}
}

func TestCancelAgentUpdateNoopAndUnknown(t *testing.T) {
	m, _, _ := newStallManager(t, time.Hour)
	c, err := m.CancelAgentUpdate("w1")
	if err != nil || c.Status != "noop" {
		t.Fatalf("cancel with nothing stored = (%+v, %v), want noop", c, err)
	}
	if _, err := m.CancelAgentUpdate("missing"); !errors.Is(err, fleet.ErrUnknown) {
		t.Errorf("cancel unknown = %v, want ErrUnknown", err)
	}
}

func TestCancelTombstoneDropsLateReports(t *testing.T) {
	m, ctx, links := newStallManager(t, time.Hour)
	out, err := m.UpdateAgent(ctx, "w1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.CancelAgentUpdate("w1"); err != nil {
		t.Fatal(err)
	}
	// Late progress/failure from the cancelled request must not resurrect state.
	for _, st := range []string{channel.AgentUpdateDownloading, channel.AgentUpdateApplying, channel.AgentUpdateFailed} {
		sendUpdateResultTarget(t, ctx, links["w1"], out.RequestID, st, "2.0.0", "late")
	}
	time.Sleep(50 * time.Millisecond)
	if u := updateOf(m, "w1"); u != nil {
		t.Fatalf("late report resurrected state: %+v", u)
	}
	// A late ok is a fact (the agent really is on the new version): accepted.
	sendUpdateResultTarget(t, ctx, links["w1"], out.RequestID, channel.AgentUpdateOK, "2.0.0", "")
	eventually(t, "late ok accepted", func() bool {
		u := updateOf(m, "w1")
		return u != nil && u.Status == channel.AgentUpdateOK
	})
}

func TestReconcileFailedFlipsToOKOnTargetVersion(t *testing.T) {
	m, ctx, links := newStallManager(t, time.Hour)
	out, err := m.UpdateAgent(ctx, "w1")
	if err != nil {
		t.Fatal(err)
	}
	sendUpdateResultTarget(t, ctx, links["w1"], out.RequestID, channel.AgentUpdateFailed, "2.0.0", "timed out: agent did not report update progress")
	eventually(t, "failed stored", func() bool {
		u := updateOf(m, "w1")
		return u != nil && u.Status == channel.AgentUpdateFailed
	})
	sendAgentVersion(t, ctx, links["w1"], "2.0.0")
	eventually(t, "failed reconciled to ok", func() bool {
		u := updateOf(m, "w1")
		return u != nil && u.Status == channel.AgentUpdateOK && u.Error == "" &&
			u.TargetVersion == "2.0.0" && u.RequestID == out.RequestID
	})
}

func TestReconcileInProgressFlipsOnlyOnVersionMatch(t *testing.T) {
	m, ctx, links := newStallManager(t, time.Hour)
	out, err := m.UpdateAgent(ctx, "w1")
	if err != nil {
		t.Fatal(err)
	}
	sendUpdateResultTarget(t, ctx, links["w1"], out.RequestID, channel.AgentUpdateDownloading, "2.0.0", "")
	eventually(t, "downloading stored", func() bool {
		u := updateOf(m, "w1")
		return u != nil && u.Status == channel.AgentUpdateDownloading
	})
	// A report of the OLD version must not touch a genuinely new in-progress update.
	sendAgentVersion(t, ctx, links["w1"], "1.0.0")
	time.Sleep(50 * time.Millisecond)
	if u := updateOf(m, "w1"); u == nil || u.Status != channel.AgentUpdateDownloading {
		t.Fatalf("old-version report clobbered in-progress update: %+v", u)
	}
	// The target version means the agent really is there.
	sendAgentVersion(t, ctx, links["w1"], "2.0.0")
	eventually(t, "in-progress reconciled to ok", func() bool {
		u := updateOf(m, "w1")
		return u != nil && u.Status == channel.AgentUpdateOK
	})
}

func TestReconcileKeepsRealRollbackFailure(t *testing.T) {
	m, ctx, links := newStallManager(t, time.Hour)
	out, err := m.UpdateAgent(ctx, "w1")
	if err != nil {
		t.Fatal(err)
	}
	sendUpdateResultTarget(t, ctx, links["w1"], out.RequestID, channel.AgentUpdateFailed, "2.0.0", "rolled back to previous version 1.0.0")
	sendAgentVersion(t, ctx, links["w1"], "1.0.0")
	time.Sleep(80 * time.Millisecond)
	u := updateOf(m, "w1")
	if u == nil || u.Status != channel.AgentUpdateFailed || !strings.Contains(u.Error, "rolled back") {
		t.Fatalf("rollback failure altered: %+v", u)
	}
}

func TestReconcileFailedForOldTargetClearedWhenAtServerVersion(t *testing.T) {
	m, ctx, links := newStallManager(t, time.Hour)
	out, err := m.UpdateAgent(ctx, "w1")
	if err != nil {
		t.Fatal(err)
	}
	// A failure recorded for an older target (1.5.0); the agent now reports the
	// server version (2.0.0) by another route: the stale failure is meaningless.
	sendUpdateResultTarget(t, ctx, links["w1"], out.RequestID, channel.AgentUpdateFailed, "1.5.0", "old failure")
	eventually(t, "failed stored", func() bool {
		u := updateOf(m, "w1")
		return u != nil && u.Status == channel.AgentUpdateFailed && u.TargetVersion == "1.5.0"
	})
	sendAgentVersion(t, ctx, links["w1"], "2.0.0")
	eventually(t, "stale failure cleared", func() bool { return updateOf(m, "w1") == nil })
}

// An entry that is already stale (registry already at the target) is fixed by
// the poll-time pass without waiting for the agent to reconnect.
func TestReconcilePollFixesStaleEntry(t *testing.T) {
	m, ctx, links, reg := newStallManagerReg(t, time.Hour)
	out, err := m.UpdateAgent(ctx, "w1")
	if err != nil {
		t.Fatal(err)
	}
	sendUpdateResultTarget(t, ctx, links["w1"], out.RequestID, channel.AgentUpdateFailed, "2.0.0", "timed out: stale")
	eventually(t, "failed stored", func() bool {
		u := updateOf(m, "w1")
		return u != nil && u.Status == channel.AgentUpdateFailed
	})
	if err := reg.Update("w1", func(mc *registry.Machine) { mc.AgentVersion = "2.0.0" }); err != nil {
		t.Fatal(err)
	}
	eventually(t, "poll reconciled stale failure", func() bool {
		u := updateOf(m, "w1")
		return u != nil && u.Status == channel.AgentUpdateOK && u.Error == ""
	})
}
