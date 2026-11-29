package panel

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/fleet"
)

// A monitor agent that stopped probing (delivery stall, T-0090) is surfaced on
// the live agent summary; a healthy one carries no stall fields.
func TestMonAgentSurfacesDeliveryStall(t *testing.T) {
	since := time.Now().Add(-time.Minute)
	a := &monAgent{ID: "m1", State: "online"}
	a.stallFrom(&fleet.MonitorHealth{Stalled: true, Since: since, Reason: "no ack for 10m", Pending: 7})
	if !a.Stalled || a.StalledReason != "no ack for 10m" || a.Unconfirmed != 7 || a.StalledSince == nil || !a.StalledSince.Equal(since) {
		t.Fatalf("stalled agent = %+v", a)
	}
	raw, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"stalled":true`) {
		t.Errorf("json = %s", raw)
	}

	for _, h := range []*fleet.MonitorHealth{nil, {Stalled: false, Reason: "old", Pending: 3}} {
		ok := &monAgent{ID: "m2"}
		ok.stallFrom(h)
		raw, _ := json.Marshal(ok)
		if ok.Stalled || strings.Contains(string(raw), "stalled") {
			t.Errorf("healthy agent shows a stall: %s", raw)
		}
		if stalledReason(h) != "" {
			t.Errorf("stalledReason(%+v) = %q", h, stalledReason(h))
		}
	}
}
