package fleet

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/channel"
)

// Reboot-window thresholds. See RebootState for what each status means.
const (
	// rebootCooldown blocks a second reboot request for the same machine
	// (double click, reboot loop).
	rebootCooldown = 2 * time.Minute
	// rebootNotObserved is how long an agent may stay online after an
	// acknowledged reboot before the panel says the reboot was not observed.
	rebootNotObserved = 3 * time.Minute
	// rebootOverdue is how long an agent may stay offline after the request
	// before the panel says it has not reconnected.
	rebootOverdue = 10 * time.Minute
	// rebootForget is when an entry for a reboot that never took the agent
	// offline is dropped entirely (after not_observed has been shown a while).
	rebootForget = rebootNotObserved + 10*time.Minute
)

// Reboot states shown by the panel.
const (
	RebootRebooting   = "rebooting"    // acknowledged; waiting for the host to go down and come back
	RebootNotObserved = "not_observed" // the agent never went offline within 3 minutes
	RebootOverdue     = "overdue"      // the agent went offline and has not reconnected within 10 minutes
)

// RebootState is the in-memory state of a force reboot for one machine
// (surfaced via MachineInfo and /ws/events). It is not persisted: after a
// server restart it is forgotten and the agent simply reconnects.
type RebootState struct {
	Status      string    `json:"status"` // rebooting | not_observed | overdue
	RequestedAt time.Time `json:"requested_at"`
}

// RebootOutcome is the result of a dispatched host reboot.
type RebootOutcome struct {
	Machine     string    `json:"machine"`
	Status      string    `json:"status"` // rebooting
	RequestedAt time.Time `json:"requested_at"`
}

type rebootEntry struct {
	at         time.Time
	sawOffline bool
	published  string // last status published to the bus
}

func (m *Manager) rebootNow() time.Time {
	if m.rbNow != nil {
		return m.rbNow()
	}
	return time.Now()
}

// status derives the entry's current status (ok=false: forget it).
func (e *rebootEntry) status(now time.Time) (string, bool) {
	age := now.Sub(e.at)
	if e.sawOffline {
		if age > rebootOverdue {
			return RebootOverdue, true
		}
		return RebootRebooting, true
	}
	if age > rebootForget {
		return "", false
	}
	if age > rebootNotObserved {
		return RebootNotObserved, true
	}
	return RebootRebooting, true
}

// rebootState returns the reboot state for a machine, or nil.
func (m *Manager) rebootState(id string) *RebootState {
	m.rbMu.Lock()
	defer m.rbMu.Unlock()
	e := m.reboots[id]
	if e == nil {
		return nil
	}
	st, ok := e.status(m.rebootNow())
	if !ok {
		return nil
	}
	return &RebootState{Status: st, RequestedAt: e.at.UTC()}
}

// rebootLinkChange is called from poll() when a link goes up or down. An agent
// that comes back after having been seen offline completes the reboot.
func (m *Manager) rebootLinkChange(id string, online bool) {
	m.rbMu.Lock()
	defer m.rbMu.Unlock()
	e := m.reboots[id]
	if e == nil {
		return
	}
	if !online {
		e.sawOffline = true
		return
	}
	if e.sawOffline {
		delete(m.reboots, id)
		m.log.Info("host reboot completed: agent reconnected", "component", "fleet", "machine", id,
			"took", m.rebootNow().Sub(e.at).Round(time.Second))
	}
}

// tickReboots publishes machines whose derived reboot status changed with the
// passage of time (rebooting -> not_observed / overdue) and drops expired
// entries. Called from poll().
func (m *Manager) tickReboots() {
	now := m.rebootNow()
	var publish []string
	m.rbMu.Lock()
	for id, e := range m.reboots {
		st, ok := e.status(now)
		if !ok {
			delete(m.reboots, id)
			publish = append(publish, id)
			continue
		}
		if st != e.published {
			e.published = st
			publish = append(publish, id)
		}
	}
	m.rbMu.Unlock()
	for _, id := range publish {
		m.publishMachine(id)
	}
}

// RebootHost reboots an agent's whole host. It enforces the safety guard
// before anything is sent:
//
//   - confirm must equal the machine id (an accidental or scripted call cannot
//     reboot a host without naming it);
//   - the machine must exist, not be removed, and be online;
//   - no reboot during an agent self-update (cancel it first);
//   - no reboot while commands are running or queued, unless force;
//   - one reboot per machine per rebootCooldown.
//
// The agent still preflights privilege and tooling and answers synchronously;
// its refusal is returned verbatim. On success the machine carries a
// RebootState until its agent reconnects.
func (m *Manager) RebootHost(ctx context.Context, machine, confirm string, force bool) (RebootOutcome, error) {
	if strings.TrimSpace(confirm) != machine {
		return RebootOutcome{}, fmt.Errorf("%w: confirm must equal the machine id %q", ErrBadRequest, machine)
	}
	mc, ok := m.cfg.Registry.Get(machine)
	if !ok || mc.Removed {
		return RebootOutcome{}, ErrUnknown
	}
	m.mu.Lock()
	n := m.nodes[machine]
	up := n != nil && n.link != nil && n.link.Online()
	m.mu.Unlock()
	if !up {
		return RebootOutcome{}, ErrOffline
	}
	if st := m.updateState(machine); st != nil {
		switch st.Status {
		case "requested", "downloading", "applying":
			return RebootOutcome{}, fmt.Errorf("%w: an agent update is in progress on %s; cancel it first", ErrBusy, machine)
		}
	}
	info, _ := m.Machine(machine)
	if busy := info.Running + info.Queued; busy > 0 && !force {
		return RebootOutcome{}, fmt.Errorf("%w: %s has %d running and %d queued command(s); rebooting would kill them (use force to reboot anyway)",
			ErrBusy, machine, info.Running, info.Queued)
	}

	// Reserve the reboot slot (check-and-set) so two concurrent requests cannot
	// both pass the cooldown.
	now := m.rebootNow()
	m.rbMu.Lock()
	if e := m.reboots[machine]; e != nil && now.Sub(e.at) < rebootCooldown {
		m.rbMu.Unlock()
		return RebootOutcome{}, fmt.Errorf("%w: a reboot of %s is already in progress", ErrBusy, machine)
	}
	entry := &rebootEntry{at: now}
	m.reboots[machine] = entry
	m.rbMu.Unlock()
	release := func() {
		m.rbMu.Lock()
		if m.reboots[machine] == entry {
			delete(m.reboots, machine)
		}
		m.rbMu.Unlock()
	}

	m.log.Warn("host reboot requested", "component", "fleet", "machine", machine,
		"force", force, "running", info.Running, "queued", info.Queued)
	res, err := m.ServiceControl(ctx, machine, channel.ServiceActionReboot)
	if err != nil {
		release()
		if strings.Contains(res.Error, "unknown service-control action") {
			return RebootOutcome{}, fmt.Errorf("%w: this agent is too old to reboot its host; update the agent first", ErrBadRequest)
		}
		if errors.Is(err, channel.ErrNotConnected) {
			return RebootOutcome{}, ErrOffline
		}
		return RebootOutcome{}, err
	}
	m.publishMachine(machine)
	return RebootOutcome{Machine: machine, Status: RebootRebooting, RequestedAt: now.UTC()}, nil
}
