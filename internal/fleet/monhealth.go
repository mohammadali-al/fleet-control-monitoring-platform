package fleet

import (
	"encoding/json"
	"time"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/channel"
)

// MonitorHealth is a monitor agent's delivery state as it last reported it
// (mon-state; in memory only). Stalled means the agent stopped probing because
// the main server has not confirmed its data for too long (T-0090).
type MonitorHealth struct {
	Stalled bool      `json:"stalled"`
	Since   time.Time `json:"since,omitempty"`
	Reason  string    `json:"reason,omitempty"`
	// Pending is the number of results the agent holds un-confirmed and
	// OldestAt the capture time of the oldest.
	Pending  int       `json:"pending"`
	OldestAt time.Time `json:"oldest_at,omitempty"`
	At       time.Time `json:"at"`
}

func (m *Manager) monitorHealth(id string) *MonitorHealth {
	m.resMu.Lock()
	defer m.resMu.Unlock()
	h := m.monHealth[id]
	if h == nil {
		return nil
	}
	cp := *h
	return &cp
}

func (m *Manager) recordMonitorState(n *node, env channel.Envelope) {
	var p channel.MonStatePayload
	if err := json.Unmarshal(env.Payload, &p); err != nil {
		m.log.Warn("bad mon-state payload", "component", "fleet", "machine", n.id, "err", err)
		return
	}
	at := p.At
	if at.IsZero() {
		at = time.Now()
	}
	h := MonitorHealth{Stalled: p.Stalled, Since: p.Since, Reason: p.Reason, Pending: max(p.Pending, 0), OldestAt: p.OldestAt, At: at}
	m.resMu.Lock()
	prev := m.monHealth[n.id]
	m.monHealth[n.id] = &h
	m.resMu.Unlock()
	if p.Stalled && (prev == nil || !prev.Stalled) {
		m.log.Warn("monitor agent stalled: probing stopped, data not confirmed", "component", "fleet", "machine", n.id, "reason", p.Reason, "pending", h.Pending)
	} else if !p.Stalled && prev != nil && prev.Stalled {
		m.log.Info("monitor agent resumed probing", "component", "fleet", "machine", n.id)
	}
	m.publishMachine(n.id)
}
