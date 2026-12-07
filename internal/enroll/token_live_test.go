package enroll

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/pki"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/registry"
)

func TestMintHandlePrivacyAndLogging(t *testing.T) {
	var logBuf bytes.Buffer
	ca, err := pki.NewCA(pki.Options{})
	if err != nil {
		t.Fatal(err)
	}
	svc, err := New(Config{
		CA: ca, Registry: registry.New(),
		PublicHost: "127.0.0.1", EnrollPort: 7445, AgentDialPort: 7444,
		Logger: slog.New(slog.NewTextHandler(&logBuf, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	h := svc.APIHandler()
	req := httptest.NewRequest(http.MethodPost, "/api/enroll/tokens", strings.NewReader(`{"role":"worker"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Remote-User", "alice")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("mint = %d %s", rec.Code, rec.Body.String())
	}
	var resp mintResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Handle == "" || resp.Code == "" || resp.Handle == resp.Code {
		t.Fatalf("invalid mint handle/code: %+v", resp)
	}
	for secret := range svc.tokens.tokens {
		if secret == resp.Handle || strings.Contains(rec.Body.String(), secret) {
			t.Fatal("mint response leaked redemption secret")
		}
		if strings.Contains(logBuf.String(), secret) {
			t.Fatal("logs leaked redemption secret")
		}
	}
	if strings.Contains(logBuf.String(), resp.Handle) || strings.Contains(logBuf.String(), resp.Code) {
		t.Fatalf("logs leaked handle or code: %s", logBuf.String())
	}

	if !svc.AuthorizeToken(resp.Handle, "alice") {
		t.Error("issuing operator alice was denied")
	}
	if svc.AuthorizeToken(resp.Handle, "bob") {
		t.Error("different operator bob was allowed")
	}
	if svc.AuthorizeToken(resp.Handle, "operator") {
		t.Error("default shared operator was allowed for alice's token")
	}
	if svc.AuthorizeToken("wrong-handle", "alice") {
		t.Error("wrong handle was allowed")
	}
}

func TestTokenScheduledExpiryAndGraceCleanup(t *testing.T) {
	ca, err := pki.NewCA(pki.Options{})
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var events []struct {
		handle   string
		released bool
	}
	svc, err := New(Config{
		CA: ca, Registry: registry.New(),
		PublicHost: "127.0.0.1", EnrollPort: 7445, AgentDialPort: 7444,
		TokenTTL:   40 * time.Millisecond,
		TokenGrace: 60 * time.Millisecond,
		Logger:     slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)),
		OnTokenEvent: func(handle string, released bool) {
			mu.Lock()
			events = append(events, struct {
				handle   string
				released bool
			}{handle: handle, released: released})
			mu.Unlock()
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	m, err := svc.Mint("worker", "operator")
	if err != nil {
		t.Fatal(err)
	}
	if st, _, ok := svc.TokenStatusByHandle(m.Token.Handle); !ok || st != TokenPending {
		t.Fatalf("initial status = (%q, %v), want pending", st, ok)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		st, _, ok := svc.TokenStatusByHandle(m.Token.Handle)
		if ok && st == TokenExpired {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if st, _, ok := svc.TokenStatusByHandle(m.Token.Handle); !ok || st != TokenExpired {
		t.Fatalf("after deadline status = (%q, %v), want expired", st, ok)
	}

	// Late redemption must fail cleanly with ErrTokenExpired.
	c1, _ := csr(t)
	if _, err := svc.Enroll(linuxReq(m.Token.Token, c1)); !errors.Is(err, ErrTokenExpired) {
		t.Fatalf("late enroll err = %v, want ErrTokenExpired", err)
	}

	// After grace period, handle is released.
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, _, ok := svc.TokenStatusByHandle(m.Token.Handle); !ok {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, _, ok := svc.TokenStatusByHandle(m.Token.Handle); ok {
		t.Fatal("handle remained active after grace period")
	}
	if svc.AuthorizeToken(m.Token.Handle, "operator") {
		t.Fatal("released handle still authorized")
	}

	mu.Lock()
	defer mu.Unlock()
	if len(events) < 2 || events[0].released || !events[len(events)-1].released {
		t.Fatalf("expected expiry then release events, got %+v", events)
	}
}

func TestTokenConcurrentRedeemAndExpiryFence(t *testing.T) {
	ca, err := pki.NewCA(pki.Options{})
	if err != nil {
		t.Fatal(err)
	}
	clk := &clock{t: time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)}
	var persistErr error
	svc, err := New(Config{
		CA: ca, Registry: registry.New(),
		PublicHost: "127.0.0.1", EnrollPort: 7445, AgentDialPort: 7444,
		TokenTTL:   5 * time.Minute,
		TokenGrace: time.Minute,
		Now:        clk.now,
		Persist:    func() error { return persistErr },
		Logger:     slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	m, err := svc.Mint("worker", "alice")
	if err != nil {
		t.Fatal(err)
	}
	c1, _ := csr(t)

	// Failed persist must not mark the token used.
	persistErr = errors.New("disk full")
	if _, err := svc.Enroll(linuxReq(m.Token.Token, c1)); !errors.Is(err, persistErr) {
		t.Fatalf("enroll on persist failure = %v", err)
	}
	if st, _, ok := svc.TokenStatusByHandle(m.Token.Handle); !ok || st != TokenPending {
		t.Fatalf("status after failed persist = (%q, %v), want pending", st, ok)
	}

	// Successful commit marks used; advancing past TTL + running expiry fence must never regress to expired.
	persistErr = nil
	res, err := svc.Enroll(linuxReq(m.Token.Token, c1))
	if err != nil {
		t.Fatal(err)
	}
	clk.advance(10 * time.Minute)
	svc.tokens.onExpiryTimer(m.Token.Handle)
	svc.ExpireDue()
	st, mid, ok := svc.TokenStatusByHandle(m.Token.Handle)
	if !ok || st != TokenUsed || mid != res.MachineID {
		t.Fatalf("status after concurrent expiry = (%q, %q, %v), want used/%s", st, mid, ok, res.MachineID)
	}
	// Legacy endpoint agrees.
	lst, lmid, lok := svc.TokenStatus(m.Token.Code)
	if !lok || lst != TokenUsed || lmid != res.MachineID {
		t.Fatalf("legacy status = (%q, %q, %v), want used/%s", lst, lmid, lok, res.MachineID)
	}
	// Grace timer releases handle.
	svc.tokens.onGraceTimer(m.Token.Handle)
	if _, _, ok := svc.TokenStatusByHandle(m.Token.Handle); ok {
		t.Fatal("handle still present after grace timer")
	}
	_ = context.Background()
}
