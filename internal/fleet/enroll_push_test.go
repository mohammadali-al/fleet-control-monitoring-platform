package fleet

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"testing"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/enroll"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/pki"
)

func TestMachinePushEnrollLifecycle(t *testing.T) {
	for _, failPersist := range []bool{false, true} {
		name := "success"
		if failPersist {
			name = "retained_after_save_failure"
		}
		t.Run(name, func(t *testing.T) {
			m := newPushManager(t)
			ca, err := pki.NewCA(pki.Options{})
			if err != nil {
				t.Fatal(err)
			}
			saveErr := errors.New("fixture save failure")
			var persistErr error
			reconciles := 0
			svc, err := enroll.New(enroll.Config{
				CA: ca, Registry: m.cfg.Registry,
				PublicHost: "fleet.example.test", EnrollPort: 7445, AgentDialPort: 7444,
				Persist:        func() error { return persistErr },
				Reconcile:      func() { reconciles++; m.reconcile() },
				Publish:        m.PublishMachine,
				ServiceControl: func(context.Context, string, string) error { return nil },
			})
			if err != nil {
				t.Fatal(err)
			}
			key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
			if err != nil {
				t.Fatal(err)
			}
			der, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{}, key)
			if err != nil {
				t.Fatal(err)
			}
			mint, err := svc.Mint("worker", "fixture-operator")
			if err != nil {
				t.Fatal(err)
			}
			req := enroll.Request{Token: mint.Token.Token, CSRPEM: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der}), Hostname: "fixture-worker", OS: "linux"}
			sub := m.Bus().Subscribe(nil)
			defer sub.Close()
			res, err := svc.Enroll(req)
			if err != nil {
				t.Fatal(err)
			}
			assertMachine := func(stopped, removed bool) {
				t.Helper()
				ev := nextPush(t, sub)
				if ev.Kind != EventMachine || ev.Machine != res.MachineID || ev.Info == nil || ev.Info.Stopped != stopped || ev.Info.Removed != removed {
					t.Fatalf("enroll lifecycle event = %+v, snapshot = %+v", ev, ev.Info)
				}
				noPush(t, sub)
			}
			assertMachine(false, false)
			if reconciles != 1 {
				t.Fatalf("enroll reconciles = %d", reconciles)
			}
			if failPersist {
				persistErr = saveErr
			}
			for _, step := range []struct {
				name             string
				run              func(context.Context, string) error
				stopped, removed bool
			}{
				{"stop", svc.Stop, true, false},
				{"start", svc.Start, false, false},
				{"detach", svc.Detach, false, true},
			} {
				if err := step.run(context.Background(), res.MachineID); !errors.Is(err, persistErr) {
					t.Fatalf("%s error = %v, want %v", step.name, err, persistErr)
				}
				assertMachine(step.stopped, step.removed)
			}
			if reconciles != 2 {
				t.Fatalf("detach reconciles = %d, want 2 even on save failure", reconciles)
			}
			// An enrollment that is rolled back on save failure has no snapshot.
			persistErr = saveErr
			mint, err = svc.Mint("worker", "fixture-operator")
			if err != nil {
				t.Fatal(err)
			}
			req.Token, req.Hostname = mint.Token.Token, "rolled-back-worker"
			if _, err := svc.Enroll(req); !errors.Is(err, saveErr) {
				t.Fatalf("failed enrollment = %v", err)
			}
			if _, ok := m.cfg.Registry.Get(req.Hostname); ok {
				t.Fatal("failed enrollment retained its registry entry")
			}
			noPush(t, sub)
		})
	}
}
