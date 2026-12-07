package panel

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/enroll"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/fleet"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/pki"
)

func attachTestEnroll(t *testing.T, e *testEnv, ttl, grace time.Duration) *enroll.Service {
	t.Helper()
	ca, err := pki.NewCA(pki.Options{})
	if err != nil {
		t.Fatal(err)
	}
	svc, err := enroll.New(enroll.Config{
		CA: ca, Registry: e.reg,
		PublicHost: "127.0.0.1", EnrollPort: 7445, AgentDialPort: 7444,
		TokenTTL:   ttl,
		TokenGrace: grace,
		Reconcile:  e.m.Reconcile,
		Publish:    e.m.PublishMachine,
		ServiceControl: func(context.Context, string, string) error {
			return nil
		},
		OnTokenEvent: func(handle string, _ bool) {
			e.m.Bus().MarkDirty(eventEnrollToken, handle)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(svc.Close)
	e.m.SetEnroll(svc)
	return svc
}

func makeTestCSR(t *testing.T) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{}, key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der})
}

func liveEnrollFixture(t *testing.T, e *testEnv) (*server, *httptest.Server) {
	t.Helper()
	s := &server{be: e.m, streams: newLiveRegistry(e.m.Bus)}
	for _, build := range liveStreamFactories {
		s.streams.register(build(s))
	}
	mux := http.NewServeMux()
	s.routesWS(mux)
	s.routesAPI(mux)
	ts := httptest.NewServer(mux)
	t.Cleanup(func() {
		ts.Close()
		s.streams.mu.Lock()
		defer s.streams.mu.Unlock()
		for _, p := range s.streams.scopes {
			s.streams.evict(p)
		}
	})
	return s, ts
}

func TestEnrollMachinesDisabledVsSupportedEmpty(t *testing.T) {
	e := newEnv(t)
	_, ts := liveEnrollFixture(t, e)

	// 1. Disabled enrollment: stream is still registered and reports enabled=false.
	var snap liveSnapshot
	fetchLive(t, ts, "/api/live/enroll.machines", "alice", "", http.StatusOK, &snap)
	var meta enrollMachinesMeta
	if err := json.Unmarshal(snap.Meta, &meta); err != nil {
		t.Fatal(err)
	}
	if meta.Enabled || len(snap.Items) != 0 {
		t.Fatalf("disabled snap = meta:%+v items:%d, want enabled=false items=0", meta, len(snap.Items))
	}

	// 2. Supported-but-empty: enabled=true with 0 items.
	attachTestEnroll(t, e, time.Minute, time.Minute)
	fetchLive(t, ts, "/api/live/enroll.machines", "alice", "", http.StatusOK, &snap)
	if err := json.Unmarshal(snap.Meta, &meta); err != nil {
		t.Fatal(err)
	}
	if !meta.Enabled || len(snap.Items) != 0 {
		t.Fatalf("supported-empty snap = meta:%+v items:%d, want enabled=true items=0", meta, len(snap.Items))
	}
}

func TestEnrollMachinesLifecycleAndMeaningfulCoalescing(t *testing.T) {
	e := newEnv(t)
	svc := attachTestEnroll(t, e, time.Minute, time.Minute)
	_, ts := liveEnrollFixture(t, e)

	// Two cross-tab WS clients subscribe to enroll.machines.
	wsA, ctxA := liveDial(t, ts, "?live=1", "alice")
	defer wsA.CloseNow()
	wsB, ctxB := liveDial(t, ts, "?live=1", "bob")
	defer wsB.CloseNow()

	var hello struct {
		Type string
		Live struct {
			Streams map[string]string
		}
	}
	liveReadType(t, ctxA, wsA, "hello", &hello)
	liveReadType(t, ctxB, wsB, "hello", &hello)
	if hello.Live.Streams["enroll.machines"] != "latest" || hello.Live.Streams["enroll.token"] != "latest" {
		t.Fatalf("hello streams = %+v", hello.Live.Streams)
	}

	liveSend(t, ctxA, wsA, liveControl{Type: "live_subscribe", ID: "em1", Stream: "enroll.machines"})
	liveSend(t, ctxB, wsB, liveControl{Type: "live_subscribe", ID: "em2", Stream: "enroll.machines"})
	var readyA, readyB liveReady
	liveReadType(t, ctxA, wsA, "live_ready", &readyA)
	liveReadType(t, ctxB, wsB, "live_ready", &readyB)

	var snap liveSnapshot
	fetchLive(t, ts, "/api/live/enroll.machines", "alice", "", http.StatusOK, &snap)
	if len(snap.Items) != 0 {
		t.Fatalf("initial enrolled items = %d, want 0", len(snap.Items))
	}

	// Unrelated machine events (non-token machine w1) must NOT produce a patch or bump revision.
	e.m.PublishMachine("w1")
	e.loop.SetOnline("w1", false)
	e.loop.SetOnline("w1", true)
	time.Sleep(100 * time.Millisecond)

	// Now mint + enroll a real token machine.
	m, err := svc.Mint("worker", "alice")
	if err != nil {
		t.Fatal(err)
	}
	res, err := svc.Enroll(enroll.Request{
		Token: m.Token.Token, CSRPEM: makeTestCSR(t),
		Hostname: "tok-box", OS: "linux", Arch: "amd64", CPUs: 4, MemBytes: 4 << 30,
	})
	if err != nil {
		t.Fatal(err)
	}

	var patchA, patchB livePatch
	liveReadType(t, ctxA, wsA, "live_patch", &patchA)
	liveReadType(t, ctxB, wsB, "live_patch", &patchB)
	if patchA.Base != snap.Revision || patchA.Revision != snap.Revision+1 {
		t.Fatalf("unrelated machine events bumped revision! base=%d rev=%d, want %d->%d",
			patchA.Base, patchA.Revision, snap.Revision, snap.Revision+1)
	}
	if len(patchA.Upserts) != 1 || patchA.Upserts[0].Key != res.MachineID {
		t.Fatalf("enroll upsert A = %+v", patchA.Upserts)
	}
	if len(patchB.Upserts) != 1 || patchB.Upserts[0].Key != res.MachineID {
		t.Fatalf("enroll upsert B = %+v", patchB.Upserts)
	}
	var em enroll.Machine
	if err := json.Unmarshal(patchA.Upserts[0].Value, &em); err != nil {
		t.Fatal(err)
	}
	if em.Online || em.Stopped || em.Specs == nil || em.Specs.CPUs != 4 {
		t.Fatalf("enrolled machine projection = %+v", em)
	}

	// Reachability online -> online:true, stopped:false.
	_ = e.reg.SetOnline(res.MachineID, true)
	e.m.PublishMachine(res.MachineID)
	liveReadType(t, ctxA, wsA, "live_patch", &patchA)
	liveReadType(t, ctxB, wsB, "live_patch", &patchB)
	_ = json.Unmarshal(patchA.Upserts[0].Value, &em)
	if !em.Online || em.Stopped {
		t.Fatalf("online projection = %+v", em)
	}

	// Stop -> stopped:true (when offline).
	_ = e.reg.SetOnline(res.MachineID, false)
	if err := svc.Stop(context.Background(), res.MachineID); err != nil {
		t.Fatal(err)
	}
	liveReadType(t, ctxA, wsA, "live_patch", &patchA)
	liveReadType(t, ctxB, wsB, "live_patch", &patchB)
	_ = json.Unmarshal(patchA.Upserts[0].Value, &em)
	if !em.Stopped || em.Online {
		t.Fatalf("stopped projection = %+v", em)
	}

	// Start -> stopped:false.
	if err := svc.Start(context.Background(), res.MachineID); err != nil {
		t.Fatal(err)
	}
	liveReadType(t, ctxA, wsA, "live_patch", &patchA)
	liveReadType(t, ctxB, wsB, "live_patch", &patchB)
	_ = json.Unmarshal(patchA.Upserts[0].Value, &em)
	if em.Stopped {
		t.Fatalf("started projection = %+v", em)
	}

	// Detach -> removed from enroll.machines on both tabs.
	if err := svc.Detach(context.Background(), res.MachineID); err != nil {
		t.Fatal(err)
	}
	liveReadType(t, ctxA, wsA, "live_patch", &patchA)
	liveReadType(t, ctxB, wsB, "live_patch", &patchB)
	if len(patchA.Removals) != 1 || patchA.Removals[0] != res.MachineID || len(patchB.Removals) != 1 {
		t.Fatalf("detach removals = A:%+v B:%+v", patchA.Removals, patchB.Removals)
	}

	// Permanent delete of detached machine keeps enroll.machines empty and clean.
	if err := e.m.Delete(context.Background(), res.MachineID); err != nil {
		t.Fatal(err)
	}
	time.Sleep(80 * time.Millisecond)
	fetchLive(t, ts, "/api/live/enroll.machines", "alice", "", http.StatusOK, &snap)
	if len(snap.Items) != 0 {
		t.Fatalf("after delete enrolled items = %d, want 0", len(snap.Items))
	}

	// Decommission via Remove on another token machine removes it from enroll.machines.
	m2, err := svc.Mint("monitor", "alice")
	if err != nil {
		t.Fatal(err)
	}
	res2, err := svc.Enroll(enroll.Request{
		Token: m2.Token.Token, CSRPEM: makeTestCSR(t),
		Hostname: "tok-mon", OS: "darwin", Arch: "arm64",
	})
	if err != nil {
		t.Fatal(err)
	}
	liveReadType(t, ctxA, wsA, "live_patch", &patchA)
	if len(patchA.Upserts) != 1 || patchA.Upserts[0].Key != res2.MachineID {
		t.Fatalf("second enroll upsert = %+v", patchA.Upserts)
	}
	if err := e.m.Remove(context.Background(), res2.MachineID, fleet.Credentials{}, true); err != nil {
		t.Fatal(err)
	}
	liveReadType(t, ctxA, wsA, "live_patch", &patchA)
	if len(patchA.Removals) != 1 || patchA.Removals[0] != res2.MachineID {
		t.Fatalf("decommission removal = %+v", patchA.Removals)
	}
}

func TestEnrollTokenPrivacyAuthLifecycleAndGraceCleanup(t *testing.T) {
	e := newEnv(t)
	svc := attachTestEnroll(t, e, 400*time.Millisecond, 200*time.Millisecond)
	s, ts := liveEnrollFixture(t, e)

	fetchWithHeader := func(path, user, scopeHeader string, wantStatus int, into any) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		if user != "" {
			req.Header.Set("Remote-User", user)
		}
		if scopeHeader != "" {
			req.Header.Set(enrollScopeHeader, scopeHeader)
		}
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != wantStatus {
			t.Fatalf("GET %s (user=%q) = %d, want %d", path, user, resp.StatusCode, wantStatus)
		}
		if into != nil {
			if err := json.NewDecoder(resp.Body).Decode(into); err != nil {
				t.Fatal(err)
			}
		}
	}

	// Mint as alice.
	m1, err := svc.Mint("worker", "alice")
	if err != nil {
		t.Fatal(err)
	}

	// URL scope must be rejected; missing header must be rejected; header on other stream must be rejected.
	fetchWithHeader("/api/live/enroll.token?scope="+m1.Token.Handle, "alice", "", http.StatusBadRequest, nil)
	fetchWithHeader("/api/live/enroll.token", "alice", "", http.StatusBadRequest, nil)
	fetchWithHeader("/api/live/machines", "alice", m1.Token.Handle, http.StatusBadRequest, nil)

	// Wrong operator and wrong handle must be rejected on both HTTP GET and WS subscribe.
	fetchWithHeader("/api/live/enroll.token", "bob", m1.Token.Handle, http.StatusForbidden, nil)
	fetchWithHeader("/api/live/enroll.token", "alice", "wrong-handle-value", http.StatusForbidden, nil)

	wsBob, ctxBob := liveDial(t, ts, "?live=1", "bob")
	defer wsBob.CloseNow()
	var hello map[string]any
	liveReadType(t, ctxBob, wsBob, "hello", &hello)
	liveSend(t, ctxBob, wsBob, liveControl{Type: "live_subscribe", ID: "t-bob", Stream: "enroll.token", Scope: m1.Token.Handle})
	var errFrame liveErrorFrame
	liveReadType(t, ctxBob, wsBob, "live_error", &errFrame)
	if errFrame.Status != http.StatusForbidden {
		t.Fatalf("bob subscribe err = %+v, want 403", errFrame)
	}

	// Shared operator identity still requires the private handle capability.
	mShared, err := svc.Mint("worker", "operator")
	if err != nil {
		t.Fatal(err)
	}
	fetchWithHeader("/api/live/enroll.token", "", "wrong-shared-handle", http.StatusForbidden, nil)
	var sharedSnap liveSnapshot
	fetchWithHeader("/api/live/enroll.token", "", mShared.Token.Handle, http.StatusOK, &sharedSnap)
	if len(sharedSnap.Items) != 1 {
		t.Fatalf("shared operator snap items = %d", len(sharedSnap.Items))
	}

	// Redemption before subscribe: redeem m1 BEFORE alice subscribes, then verify snapshot delivers used + machine_id.
	res1, err := svc.Enroll(enroll.Request{
		Token: m1.Token.Token, CSRPEM: makeTestCSR(t),
		Hostname: "early-redeem", OS: "linux", Arch: "amd64",
	})
	if err != nil {
		t.Fatal(err)
	}
	var snapUsed liveSnapshot
	fetchWithHeader("/api/live/enroll.token", "alice", m1.Token.Handle, http.StatusOK, &snapUsed)
	if len(snapUsed.Items) != 1 || snapUsed.Items[0].Key != "status" {
		t.Fatalf("early redeem snap = %+v", snapUsed)
	}
	var stUsed enrollTokenStatus
	if err := json.Unmarshal(snapUsed.Items[0].Value, &stUsed); err != nil {
		t.Fatal(err)
	}
	if stUsed.State != enroll.TokenUsed || stUsed.MachineID != res1.MachineID {
		t.Fatalf("early redeem status = %+v, want used/%s", stUsed, res1.MachineID)
	}

	// Scheduled expiry without any machine event, plus reconnect recovery across terminal expired state.
	m2, err := svc.Mint("worker", "alice")
	if err != nil {
		t.Fatal(err)
	}
	wsAlice, ctxAlice := liveDial(t, ts, "?live=1", "alice")
	liveReadType(t, ctxAlice, wsAlice, "hello", &hello)
	liveSend(t, ctxAlice, wsAlice, liveControl{Type: "live_subscribe", ID: "t-2", Stream: "enroll.token", Scope: m2.Token.Handle})
	var ready2 liveReady
	rawReady := liveReadType(t, ctxAlice, wsAlice, "live_ready", &ready2)
	if strings.Contains(rawReady, m2.Token.Handle) || strings.Contains(rawReady, m2.Token.Code) || strings.Contains(rawReady, m2.Token.Token) {
		t.Fatalf("ready frame leaked token credential: %s", rawReady)
	}
	var snap2 liveSnapshot
	fetchWithHeader("/api/live/enroll.token", "alice", m2.Token.Handle, http.StatusOK, &snap2)
	var st2 enrollTokenStatus
	_ = json.Unmarshal(snap2.Items[0].Value, &st2)
	if st2.State != enroll.TokenPending {
		t.Fatalf("m2 initial state = %+v, want pending", st2)
	}

	// Disconnect while pending, let deadline pass, then reconnect within grace period.
	_ = wsAlice.Close(websocket.StatusNormalClosure, "reconnect-test")
	time.Sleep(500 * time.Millisecond)

	wsAlice2, ctxAlice2 := liveDial(t, ts, "?live=1", "alice")
	defer wsAlice2.CloseNow()
	liveReadType(t, ctxAlice2, wsAlice2, "hello", &hello)
	liveSend(t, ctxAlice2, wsAlice2, liveControl{
		Type: "live_subscribe", ID: "t-2b", Stream: "enroll.token", Scope: m2.Token.Handle,
		Epoch: ready2.Epoch, Revision: &snap2.Revision,
	})
	var ready2b liveReady
	liveReadType(t, ctxAlice2, wsAlice2, "live_ready", &ready2b)
	if ready2b.ReplayFrom != nil {
		var patch2 livePatch
		rawPatch := liveReadType(t, ctxAlice2, wsAlice2, "live_patch", &patch2)
		if strings.Contains(rawPatch, m2.Token.Handle) || strings.Contains(rawPatch, m2.Token.Code) || strings.Contains(rawPatch, m2.Token.Token) {
			t.Fatalf("patch frame leaked credential: %s", rawPatch)
		}
		_ = json.Unmarshal(patch2.Upserts[0].Value, &st2)
	} else {
		fetchWithHeader("/api/live/enroll.token", "alice", m2.Token.Handle, http.StatusOK, &snap2)
		_ = json.Unmarshal(snap2.Items[0].Value, &st2)
	}
	if st2.State != enroll.TokenExpired {
		t.Fatalf("reconnected terminal state = %+v, want expired", st2)
	}

	// Reconnect across terminal used state as well.
	m3, err := svc.Mint("worker", "alice")
	if err != nil {
		t.Fatal(err)
	}
	liveSend(t, ctxAlice2, wsAlice2, liveControl{Type: "live_subscribe", ID: "t-3", Stream: "enroll.token", Scope: m3.Token.Handle})
	var ready3 liveReady
	liveReadType(t, ctxAlice2, wsAlice2, "live_ready", &ready3)
	var snap3 liveSnapshot
	fetchWithHeader("/api/live/enroll.token", "alice", m3.Token.Handle, http.StatusOK, &snap3)
	_ = wsAlice2.Close(websocket.StatusNormalClosure, "reconnect-used")
	res3, err := svc.Enroll(enroll.Request{
		Token: m3.Token.Token, CSRPEM: makeTestCSR(t),
		Hostname: "reconnect-used", OS: "linux", Arch: "amd64",
	})
	if err != nil {
		t.Fatal(err)
	}
	wsAlice3, ctxAlice3 := liveDial(t, ts, "?live=1", "alice")
	defer wsAlice3.CloseNow()
	liveReadType(t, ctxAlice3, wsAlice3, "hello", &hello)
	liveSend(t, ctxAlice3, wsAlice3, liveControl{
		Type: "live_subscribe", ID: "t-3b", Stream: "enroll.token", Scope: m3.Token.Handle,
		Epoch: ready3.Epoch, Revision: &snap3.Revision,
	})
	var ready3b liveReady
	liveReadType(t, ctxAlice3, wsAlice3, "live_ready", &ready3b)
	var st3 enrollTokenStatus
	if ready3b.ReplayFrom != nil {
		var patch3 livePatch
		liveReadType(t, ctxAlice3, wsAlice3, "live_patch", &patch3)
		_ = json.Unmarshal(patch3.Upserts[0].Value, &st3)
	} else {
		fetchWithHeader("/api/live/enroll.token", "alice", m3.Token.Handle, http.StatusOK, &snap3)
		_ = json.Unmarshal(snap3.Items[0].Value, &st3)
	}
	if st3.State != enroll.TokenUsed || st3.MachineID != res3.MachineID {
		t.Fatalf("reconnected used state = %+v, want used/%s", st3, res3.MachineID)
	}

	// Unsubscribe after terminal state, then wait for grace cleanup to release handle & projection cache.
	liveSend(t, ctxAlice3, wsAlice3, liveControl{Type: "live_unsubscribe", ID: "t-3b"})
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if !svc.AuthorizeToken(m2.Token.Handle, "alice") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if svc.AuthorizeToken(m2.Token.Handle, "alice") {
		t.Fatal("m2 handle not released after grace")
	}
	// Projection cache for released handle must also be evicted.
	s.streams.mu.Lock()
	for k := range s.streams.scopes {
		if k.stream == "enroll.token" && (k.scope == m1.Token.Handle || k.scope == m2.Token.Handle) {
			s.streams.mu.Unlock()
			t.Fatalf("stale projection cache remained for released handle %q", k.scope)
		}
	}
	s.streams.mu.Unlock()

	fetchWithHeader("/api/live/enroll.token", "alice", m2.Token.Handle, http.StatusForbidden, nil)
	logs := e.logs.String()
	for _, secret := range []string{m1.Token.Handle, m1.Token.Code, m1.Token.Token, m2.Token.Handle, m2.Token.Code, m2.Token.Token} {
		if strings.Contains(logs, secret) {
			t.Fatalf("panel logs leaked %q: %s", secret, logs)
		}
	}
}
