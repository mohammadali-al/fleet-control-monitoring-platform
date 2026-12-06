package main

// End-to-end regression test for the live machine-push pipeline (T-0120 server
// broadcast coverage + T-0121 client contract). Stands up the REAL panel server,
// a REAL fleet.Manager and the REAL token-enroll service, connects a real
// /ws/events WebSocket client, then drives real operator operations and asserts
// the exact frames arrive in order with correct fields.
//
// Run ONLY this test, never the whole panel suite (which includes PTY tests that
// hang in the sandbox):
//   go test ./cmd/fleet-server/ -run TestMachinePushEndToEnd -count=1 -v
import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/agent"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/capture"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/channel"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/exec"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/fleet"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/fleet/fleettest"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/onboard"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/panel"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/registry"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/web"
)

type pushNoCapture struct{}
type pushNoSessionCapture struct{}

func (pushNoCapture) Capture(string, string) (agent.SessionCapture, error) {
	return pushNoSessionCapture{}, nil
}
func (pushNoCapture) Close()                                {}
func (pushNoSessionCapture) Stop() (capture.Summary, error) { return capture.Summary{}, nil }

func TestMachinePushEndToEnd(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	mt, err := fleettest.NewMTLS()
	if err != nil {
		t.Fatal(err)
	}
	ln, err := mt.ListenAgents("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	reg := registry.New()
	dataDir := t.TempDir()
	gate, err := exec.NewGate([]byte("verification-only-secret"), nil)
	if err != nil {
		t.Fatal(err)
	}
	mgr, err := fleet.New(fleet.Config{
		Registry: reg, Gate: gate, GateSecret: []byte("verification-only-secret"),
		AgentDial: ln, PollInterval: 10 * time.Millisecond, Logger: quiet(),
		Provisioner: &onboard.Provisioner{CA: mt.CA, Registry: reg, Store: registry.NewStore(dataDir)},
	})
	if err != nil {
		t.Fatal(err)
	}
	mgr.Start(ctx)
	t.Cleanup(func() { cancel(); mgr.Close() })
	cfg := serverCfg()
	cfg.AgentDialAddr = ln.Addr().String()
	cfg.EnrollHost = "127.0.0.1"
	svc, err := newEnroll(cfg, dataDir, mgr, quiet())
	if err != nil {
		t.Fatal(err)
	}
	ph, err := panel.New(panel.Options{Assets: web.FS, Templates: web.Templates, Backend: mgr, Logger: quiet()})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(withEnroll(ph, svc))
	t.Cleanup(srv.Close)
	enrollSrv := httptest.NewUnstartedServer(svc.Handler())
	enrollSrv.TLS = svc.TLSConfig()
	enrollSrv.StartTLS()
	t.Cleanup(enrollSrv.Close)
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http")+"/ws/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ws.CloseNow() })
	type frame struct {
		Type    string             `json:"type"`
		Machine *fleet.MachineInfo `json:"machine"`
		On      string             `json:"on"`
		Event   string             `json:"event"`
		Session string             `json:"session"`
		State   string             `json:"state"`
		Stream  string             `json:"stream"`
		Data    []byte             `json:"data"`
		Exit    *exec.ExitPayload  `json:"exit"`
	}
	read := func() (frame, map[string]json.RawMessage) {
		t.Helper()
		readCtx, stop := context.WithTimeout(ctx, 5*time.Second)
		defer stop()
		kind, raw, err := ws.Read(readCtx)
		if err != nil {
			t.Fatalf("missing /ws/events frame: %v", err)
		}
		if kind != websocket.MessageText {
			t.Fatalf("frame is not text: %v", kind)
		}
		var f frame
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &f); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, &fields); err != nil {
			t.Fatal(err)
		}
		if f.Machine != nil {
			t.Logf("WS machine id=%s state=%s running=%d queued=%d removed=%v groups=%v", f.Machine.ID, f.Machine.State, f.Machine.Running, f.Machine.Queued, f.Machine.Removed, f.Machine.Groups)
		} else {
			t.Logf("WS type=%s event=%s state=%s on=%s session=%s", f.Type, f.Event, f.State, f.On, f.Session)
		}
		return f, fields
	}
	post := func(path string, body any, status int) []byte {
		t.Helper()
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+path, bytes.NewReader(b))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Remote-User", "verify-operator")
		res, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		raw, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatal(err)
		}
		if res.StatusCode != status {
			t.Fatalf("POST %s = %d %s, want %d", path, res.StatusCode, raw, status)
		}
		return raw
	}
	f, fields := read()
	if f.Type != "hello" || len(fields) != 1 {
		t.Fatalf("first frame = %+v", f)
	}

	// Real token consumption, CSR signing and persistence through HTTPS handler.
	mint, err := svc.Mint("worker", "verify-operator")
	if err != nil {
		t.Fatal(err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	csr, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{}, key)
	if err != nil {
		t.Fatal(err)
	}
	form := url.Values{"hostname": {"verify-worker"}, "os": {"linux"}, "arch": {"amd64"}, "cpus": {"2"}, "csr": {string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: csr}))}}
	req, err := http.NewRequestWithContext(ctx, "POST", enrollSrv.URL+"/enroll/csr", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Authorization", "Bearer "+mint.Token.Token)
	res, err := enrollSrv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(res.Body)
	res.Body.Close()
	if err != nil || res.StatusCode != 200 {
		t.Fatalf("enroll status=%d err=%v", res.StatusCode, err)
	}
	id, cert, ok := strings.Cut(string(raw), "\n")
	if !ok || id != "verify-worker" {
		t.Fatalf("enroll id = %q", id)
	}
	f, fields = read()
	if f.Type != "machine" || len(fields) != 2 || f.Machine == nil || f.Machine.ID != id || f.Machine.Role != "worker" || f.Machine.ConnectMode != "agent_dial" || !f.Machine.Provisioned || f.Machine.EnrolledVia != "token" || f.Machine.State != "offline" || f.Machine.Removed || f.Machine.Running != 0 || f.Machine.Queued != 0 {
		t.Fatalf("enrollment snapshot = %+v", f)
	}
	t.Log("PASS enrollment: previously unknown id immediately pushed with full offline/provisioned/token snapshot")

	// Use the CSR's actual issued identity, not a separately issued helper cert.
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	tlsCfg, err := channel.AgentDialTLSConfig([]byte(cert), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), mt.CA.CertPEM(), mt.ServerID)
	if err != nil {
		t.Fatal(err)
	}
	ra, err := mt.StartDialingAgent(id, ln.Addr().String(), agent.Config{
		DataDir: t.TempDir(), Logger: quiet(), TermGrace: 100 * time.Millisecond,
		CaptureFactory: func(context.Context, capture.Config) (agent.Capturer, error) { return pushNoCapture{}, nil },
	}, agent.DialSettings{TLS: tlsCfg})
	if err != nil {
		t.Fatal(err)
	}
	agentStopped := false
	t.Cleanup(func() {
		if !agentStopped {
			_ = ra.Stop()
		}
	})
	for {
		f, _ = read()
		if f.Type != "machine" || f.Machine == nil || f.Machine.ID != id {
			t.Fatalf("expected connecting machine snapshot, got %+v", f)
		}
		if f.Machine.State == "online" {
			break
		}
	}
	t.Log("PASS real enrolled agent connected over mTLS and pushed online")

	command := "sleep 0.15; printf 'verify-push-output\\n'"
	raw = post("/api/commands", map[string]any{"machines": []string{id}, "command": command, "timeout_sec": 5}, 202)
	var submitted struct {
		Results []struct {
			Session string `json:"session"`
		} `json:"results"`
	}
	if err := json.Unmarshal(raw, &submitted); err != nil {
		t.Fatal(err)
	}
	if len(submitted.Results) != 1 || submitted.Results[0].Session == "" {
		t.Fatalf("submit = %s", raw)
	}
	session := submitted.Results[0].Session
	var output strings.Builder
	for _, want := range []struct {
		event, state    string
		running, queued int
	}{
		{"queued", "queued", 0, 1}, {"running", "running", 1, 0}, {"exited", "finished", 0, 0},
	} {
		for {
			f, _ = read()
			if f.Type == "chunk" {
				if f.On != id || f.Session != session || f.Stream != "stdout" {
					t.Fatalf("wrong output identity: %+v", f)
				}
				output.Write(f.Data)
				continue
			}
			// Agent metadata/telemetry may independently publish machine snapshots.
			if f.Type == "machine" && f.Machine != nil && f.Machine.ID == id {
				continue
			}
			break
		}
		if f.Type != "command" || f.Event != want.event || f.State != want.state || f.Session != session || f.On != id {
			t.Fatalf("want command %s, got %+v", want.event, f)
		}
		if want.event == "exited" && (f.Exit == nil || f.Exit.ExitCode != 0 || f.Exit.Reason != exec.ReasonExited) {
			t.Fatalf("exit = %+v", f.Exit)
		}
		f, fields = read()
		if f.Type != "machine" || len(fields) != 2 || f.Machine == nil || f.Machine.ID != id || f.Machine.State != "online" || f.Machine.Running != want.running || f.Machine.Queued != want.queued {
			t.Errorf("FAIL %s immediate machine snapshot: %+v; machine=%+v; want running=%d queued=%d", want.event, f, f.Machine, want.running, want.queued)
		} else {
			t.Logf("PASS command %s -> machine running=%d queued=%d", want.event, want.running, want.queued)
		}
	}
	if output.String() != "verify-push-output\n" {
		t.Errorf("real command output = %q", output.String())
	}

	post("/api/machines/"+id+"/groups", map[string]any{"groups": []string{"edge", "gpu"}}, 200)
	for {
		f, _ = read()
		if f.Type != "machine" || f.Machine == nil || f.Machine.ID != id {
			t.Fatalf("expected groups machine, got %+v", f)
		}
		if reflect.DeepEqual(f.Machine.Groups, []string{"edge", "gpu"}) {
			break
		}
	}
	if f.Machine.Running != 0 || f.Machine.Queued != 0 || f.Machine.State != "online" {
		t.Fatalf("groups snapshot = %+v", f.Machine)
	}
	t.Log("PASS HTTP watchdog groups -> machine with exact groups [edge gpu]")

	if err := ra.Stop(); err != nil {
		t.Fatal(err)
	}
	agentStopped = true
	for {
		f, _ = read()
		if f.Type != "machine" || f.Machine == nil || f.Machine.ID != id {
			t.Fatalf("expected offline machine, got %+v", f)
		}
		if f.Machine.State == "reconnecting" {
			break
		}
	}
	t.Log("PASS real agent disconnect -> reconnecting machine push")
	post("/api/machines/"+id+"/remove", map[string]any{"skip_remote": true}, 200)
	for {
		f, _ = read()
		if f.Type != "machine" || f.Machine == nil || f.Machine.ID != id {
			t.Fatalf("expected decommission machine, got %+v", f)
		}
		if f.Machine.Removed {
			break
		}
	}
	if f.Machine.State != "offline" {
		t.Fatalf("decommissioned snapshot = %+v", f.Machine)
	}
	t.Log("PASS HTTP decommission -> removed=true/offline machine snapshot")
	post("/api/machines/"+id+"/delete", map[string]any{}, 200)
	f, fields = read()
	if f.Type != "machine_removed" || f.On != id || len(fields) != 2 {
		t.Fatalf("tombstone = %+v fields=%v", f, fields)
	}
	if _, ok := mgr.Machine(id); ok {
		t.Error("deleted machine still exists in manager")
	}
	get, err := srv.Client().Get(srv.URL + "/api/machines/" + id)
	if err != nil {
		t.Fatal(err)
	}
	get.Body.Close()
	if get.StatusCode != 404 {
		t.Errorf("deleted machine HTTP status = %d, want 404", get.StatusCode)
	}
	t.Log("PASS HTTP permanent delete -> exact {type:machine_removed,on:id} tombstone and GET 404")
}
