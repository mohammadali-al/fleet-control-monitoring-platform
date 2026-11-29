package panel

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/fleet"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/web"
)

// ctlBackend stubs just the T-0093 endpoints; every other Backend method would
// panic (nil embedded interface) and none is reached by these routes.
type ctlBackend struct {
	Backend
	cancelErr  error
	cancelOut  fleet.AgentUpdateCancelOutcome
	rebootErr  error
	rebootArgs []string
}

func (b *ctlBackend) CancelAgentUpdate(machine string) (fleet.AgentUpdateCancelOutcome, error) {
	if b.cancelErr != nil {
		return fleet.AgentUpdateCancelOutcome{}, b.cancelErr
	}
	out := b.cancelOut
	out.Machine = machine
	return out, nil
}

func (b *ctlBackend) RebootHost(_ context.Context, machine, confirm string, force bool) (fleet.RebootOutcome, error) {
	b.rebootArgs = []string{machine, confirm, fmt.Sprint(force)}
	if b.rebootErr != nil {
		return fleet.RebootOutcome{}, b.rebootErr
	}
	return fleet.RebootOutcome{Machine: machine, Status: fleet.RebootRebooting, RequestedAt: time.Unix(0, 0).UTC()}, nil
}

func ctlServer(t *testing.T, be Backend) *httptest.Server {
	t.Helper()
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	h, err := New(Options{Assets: web.FS, Templates: web.Templates, Backend: be, Logger: quiet})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv
}

func postJSON(t *testing.T, url, ct, payload string) (int, string) {
	t.Helper()
	req, err := http.NewRequest("POST", url, strings.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	if ct != "" {
		req.Header.Set("Content-Type", ct)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestCancelAgentUpdateEndpoint(t *testing.T) {
	be := &ctlBackend{cancelOut: fleet.AgentUpdateCancelOutcome{Status: "canceled", PreviousStatus: "downloading", RequestID: "r1"}}
	srv := ctlServer(t, be)
	url := srv.URL + "/api/machines/w1/update/cancel"

	if code, b := postJSON(t, url, "application/json", `{}`); code != http.StatusOK ||
		!strings.Contains(b, `"status":"canceled"`) || !strings.Contains(b, `"previous_status":"downloading"`) || !strings.Contains(b, `"machine":"w1"`) {
		t.Errorf("cancel = (%d, %s), want 200 canceled", code, b)
	}
	if code, _ := postJSON(t, url, "application/json", ""); code != http.StatusOK {
		t.Errorf("cancel with empty body = %d, want 200", code)
	}
	if code, _ := postJSON(t, url, "text/plain", `{}`); code != http.StatusUnsupportedMediaType {
		t.Errorf("cancel non-JSON = %d, want 415", code)
	}
	if code, _ := postJSON(t, url, "application/json", `{"bad":1}`); code != http.StatusBadRequest {
		t.Errorf("cancel bad body = %d, want 400", code)
	}
	be.cancelErr = fleet.ErrUnknown
	if code, _ := postJSON(t, url, "application/json", `{}`); code != http.StatusNotFound {
		t.Errorf("cancel unknown = %d, want 404", code)
	}
	if code, _ := postJSON(t, noBackend(t).URL+"/api/machines/w1/update/cancel", "application/json", `{}`); code != http.StatusServiceUnavailable {
		t.Errorf("cancel without backend = %d, want 503", code)
	}
}

func TestRebootEndpointGuardMapping(t *testing.T) {
	be := &ctlBackend{}
	srv := ctlServer(t, be)
	url := srv.URL + "/api/machines/w1/reboot"

	code, b := postJSON(t, url, "application/json", `{"confirm":"w1"}`)
	if code != http.StatusOK || !strings.Contains(b, `"status":"rebooting"`) {
		t.Fatalf("reboot = (%d, %s), want 200 rebooting", code, b)
	}
	if got := strings.Join(be.rebootArgs, ","); got != "w1,w1,false" {
		t.Errorf("backend args = %s, want w1,w1,false", got)
	}
	if code, _ := postJSON(t, url, "application/json", `{"confirm":"w1","force":true}`); code != http.StatusOK {
		t.Fatalf("forced reboot = %d", code)
	}
	if got := strings.Join(be.rebootArgs, ","); got != "w1,w1,true" {
		t.Errorf("forced backend args = %s, want w1,w1,true", got)
	}

	// The body is required, strict JSON, and JSON content type.
	if code, _ := postJSON(t, url, "application/json", ``); code != http.StatusBadRequest {
		t.Errorf("empty body = %d, want 400", code)
	}
	if code, _ := postJSON(t, url, "application/json", `{"confirm":"w1","x":1}`); code != http.StatusBadRequest {
		t.Errorf("unknown field = %d, want 400", code)
	}
	if code, _ := postJSON(t, url, "text/plain", `{"confirm":"w1"}`); code != http.StatusUnsupportedMediaType {
		t.Errorf("non-JSON = %d, want 415", code)
	}

	for _, tc := range []struct {
		err  error
		want int
	}{
		{fmt.Errorf("%w: confirm must equal the machine id", fleet.ErrBadRequest), http.StatusBadRequest},
		{fmt.Errorf("%w: an agent update is in progress", fleet.ErrBusy), http.StatusConflict},
		{fleet.ErrOffline, http.StatusConflict},
		{fleet.ErrUnknown, http.StatusNotFound},
		{fmt.Errorf("agent says no"), http.StatusBadGateway},
	} {
		be.rebootErr = tc.err
		if code, b := postJSON(t, url, "application/json", `{"confirm":"w1"}`); code != tc.want {
			t.Errorf("reboot error %v = (%d, %s), want %d", tc.err, code, b, tc.want)
		}
	}
	if code, _ := postJSON(t, noBackend(t).URL+"/api/machines/w1/reboot", "application/json", `{"confirm":"w1"}`); code != http.StatusServiceUnavailable {
		t.Errorf("reboot without backend = %d, want 503", code)
	}
}

func TestMachinesBundleHasUpdateControlsAndReboot(t *testing.T) {
	srv := noBackend(t)
	status, _, js := body(t, srv.URL+"/assets/dist/app.js")
	if status != 200 || len(js) == 0 {
		t.Fatalf("GET /assets/dist/app.js = %d (len=%d)", status, len(js))
	}
	for _, want := range []string{
		"/update/cancel",
		"Cancel update",
		"Dismiss",
		"Retry",
		"/reboot",
		"Force reboot",
		"Reboot host",
		"Reboot anyway",
		"to confirm",
		"This reboots the whole host, not just the agent.",
		"Rebooting...",
		"Reboot not observed",
		"No reconnect after 10 min",
	} {
		if !strings.Contains(js, want) {
			t.Errorf("SPA bundle lacks %q", want)
		}
	}
}
