package panel

import "github.com/mohammadali-al/fleet-control-monitoring-platform/internal/fleet"

// stalledReason is the reason a monitor agent reported for stopping probing
// (T-0090), or "" when it is not stalled.
func stalledReason(h *fleet.MonitorHealth) string {
	if h == nil || !h.Stalled {
		return ""
	}
	return h.Reason
}
