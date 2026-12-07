package main

import (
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

func TestEnrollLiveEndToEnd(t *testing.T) {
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

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws/events?live=1"
	ws, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"Remote-User": {"e2e-operator"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ws.CloseNow() })

	readFrame := func() map[string]any {
		t.Helper()
		rctx, stop := context.WithTimeout(ctx, 5*time.Second)
		defer stop()
		_, raw, err := ws.Read(rctx)
		if err != nil {
			t.Fatalf("ws read: %v", err)
		}
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	sendCtl := func(m any) {
		t.Helper()
		b, _ := json.Marshal(m)
		if err := ws.Write(ctx, websocket.MessageText, b); err != nil {
			t.Fatal(err)
		}
	}

	hello := readFrame()
	liveMeta, _ := hello["live"].(map[string]any)
	streams, _ := liveMeta["streams"].(map[string]any)
	if streams["machines"] != "latest" || streams["enroll.machines"] != "latest" || streams["enroll.token"] != "latest" {
		t.Fatalf("live hello streams = %+v", streams)
	}

	sendCtl(map[string]any{"type": "live_subscribe", "id": "m1", "stream": "machines"})
	sendCtl(map[string]any{"type": "live_subscribe", "id": "em1", "stream": "enroll.machines"})

	waitReady := func(id string) {
		t.Helper()
		for {
			f := readFrame()
			if f["type"] == "live_ready" && f["id"] == id {
				return
			}
			if f["type"] == "live_error" && f["id"] == id {
				t.Fatalf("unexpected live_error for %s: %+v", id, f)
			}
		}
	}
	waitReady("m1")
	waitReady("em1")

	// Mint token via operator API.
	mintReq, _ := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/api/enroll/tokens", strings.NewReader(`{"role":"worker"}`))
	mintReq.Header.Set("Content-Type", "application/json")
	mintReq.Header.Set("Remote-User", "e2e-operator")
	mintResp, err := srv.Client().Do(mintReq)
	if err != nil {
		t.Fatal(err)
	}
	mintRaw, _ := io.ReadAll(mintResp.Body)
	mintResp.Body.Close()
	if mintResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/enroll/tokens = %d %s", mintResp.StatusCode, mintRaw)
	}
	var minted struct {
		Code   string `json:"code"`
		Handle string `json:"handle"`
	}
	if err := json.Unmarshal(mintRaw, &minted); err != nil || minted.Handle == "" {
		t.Fatalf("mint body = %s err=%v", mintRaw, err)
	}

	// Fetch script via code to obtain redemption token and redeem over TLS.
	scriptResp, err := enrollSrv.Client().Get(enrollSrv.URL + "/enroll/e/" + minted.Code)
	if err != nil {
		t.Fatal(err)
	}
	scriptBytes, _ := io.ReadAll(scriptResp.Body)
	scriptResp.Body.Close()
	if scriptResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /enroll/e/%s = %d", minted.Code, scriptResp.StatusCode)
	}
	var secretToken string
	for _, line := range strings.Split(string(scriptBytes), "\n") {
		if strings.HasPrefix(line, "TOKEN=") {
			secretToken = strings.Trim(strings.TrimPrefix(line, "TOKEN="), `"'`)
			break
		}
	}
	if secretToken == "" {
		t.Fatal("could not extract TOKEN from bootstrap script")
	}

	// Subscribe to private enroll.token.
	sendCtl(map[string]any{"type": "live_subscribe", "id": "tok1", "stream": "enroll.token", "scope": minted.Handle})
	waitReady("tok1")

	// Redeem over TLS /enroll/csr.
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	csrDER, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{}, key)
	if err != nil {
		t.Fatal(err)
	}
	form := url.Values{
		"hostname": {"e2e-tok-worker"}, "os": {"linux"}, "arch": {"amd64"}, "cpus": {"2"},
		"csr": {string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: csrDER}))},
	}
	csrReq, _ := http.NewRequestWithContext(ctx, http.MethodPost, enrollSrv.URL+"/enroll/csr", strings.NewReader(form.Encode()))
	csrReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	csrReq.Header.Set("Authorization", "Bearer "+secretToken)
	csrResp, err := enrollSrv.Client().Do(csrReq)
	if err != nil {
		t.Fatal(err)
	}
	csrRaw, _ := io.ReadAll(csrResp.Body)
	csrResp.Body.Close()
	if csrResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /enroll/csr = %d %s", csrResp.StatusCode, csrRaw)
	}
	id, certPEM, _ := strings.Cut(string(csrRaw), "\n")

	// Wait for enroll.token used patch and enroll.machines upsert patch.
	var sawTokenUsed, sawEnrolledRow bool
	for !sawTokenUsed || !sawEnrolledRow {
		f := readFrame()
		if f["type"] != "live_patch" {
			continue
		}
		if f["id"] == "tok1" {
			upserts, _ := f["upserts"].([]any)
			for _, u := range upserts {
				item, _ := u.(map[string]any)
				val, _ := item["value"].(map[string]any)
				if val["state"] == "used" && val["machine_id"] == id {
					sawTokenUsed = true
				}
			}
		}
		if f["id"] == "em1" {
			upserts, _ := f["upserts"].([]any)
			for _, u := range upserts {
				item, _ := u.(map[string]any)
				if item["key"] == id {
					sawEnrolledRow = true
				}
			}
		}
	}

	// Start dialing agent and verify enroll.machines pushes online:true.
	keyDER, _ := x509.MarshalECPrivateKey(key)
	tlsCfg, err := channel.AgentDialTLSConfig([]byte(certPEM), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), mt.CA.CertPEM(), mt.ServerID)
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
	t.Cleanup(func() { _ = ra.Stop() })

	sawOnline := false
	for !sawOnline {
		f := readFrame()
		if f["type"] == "live_patch" && f["id"] == "em1" {
			upserts, _ := f["upserts"].([]any)
			for _, u := range upserts {
				item, _ := u.(map[string]any)
				val, _ := item["value"].(map[string]any)
				if item["key"] == id && val["online"] == true {
					sawOnline = true
				}
			}
		}
	}

	// Detach and verify removal patch arrives on enroll.machines.
	detReq, _ := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/api/enroll/machines/"+id+"/detach", strings.NewReader(`{}`))
	detReq.Header.Set("Content-Type", "application/json")
	detReq.Header.Set("Remote-User", "e2e-operator")
	detResp, err := srv.Client().Do(detReq)
	if err != nil {
		t.Fatal(err)
	}
	detResp.Body.Close()
	if detResp.StatusCode != http.StatusOK {
		t.Fatalf("POST detach = %d", detResp.StatusCode)
	}

	sawDetach := false
	for !sawDetach {
		f := readFrame()
		if f["type"] == "live_patch" && f["id"] == "em1" {
			removals, _ := f["removals"].([]any)
			for _, r := range removals {
				if r == id {
					sawDetach = true
				}
			}
		}
	}
}
