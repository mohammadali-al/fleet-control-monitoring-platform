package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/capture"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/channel"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/config"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/exec"
)

func storageWorker(t *testing.T) *worker {
	t.Helper()
	w := &worker{cfg: Config{DataDir: t.TempDir(), MachineID: "synthetic"}, log: slog.New(slog.NewTextHandler(io.Discard, nil)), base: context.Background(), capResources: capture.NewResources(), capJobStarted: true, capWake: make(chan struct{}, 1)}
	w.sender = &lazySender{}
	w.pip = newPublicIPReporter(w.sender, w.log, func() context.Context { return w.base })
	return w
}
func syncCapture(w *worker, p *config.CaptureConfig) error {
	w.mu.Lock()
	e := w.applyCaptureLocked(p)
	w.mu.Unlock()
	if e == nil {
		w.reconcileCapture(w.base)
	}
	return e
}
func TestNativeConfigActivationRetryOfflineAndReset(t *testing.T) {
	w := storageWorker(t)
	calls := 0
	fail := false
	w.cfg.CaptureFactory = func(context.Context, capture.Config) (Capturer, error) {
		calls++
		if fail {
			return nil, errors.New("synthetic transient")
		}
		return &manifestLegacyCapturer{}, nil
	}
	native := config.CaptureConfig{StorageConfig: config.StorageConfig{StorageFormat: "fev1"}}
	if e := syncCapture(w, &native); e != nil {
		t.Fatal(e)
	}
	if calls != 0 || !w.capPending || w.capt != nil {
		t.Fatal("fresh native activation bypassed capability")
	}
	w.observeCaptureTransport(channel.Transport{Binary: true})
	w.reconcileCapture(w.base)
	if calls != 1 || !w.capActivated || w.capPending || w.capt == nil {
		t.Fatal("compatible activation failed")
	}
	// Same-root fresh process works offline only because the explicit proof exists.
	restart := storageWorker(t)
	restart.cfg.DataDir = w.cfg.DataDir
	restart.cfg.CaptureFactory = w.cfg.CaptureFactory
	if e := syncCapture(restart, &native); e != nil || restart.capt == nil || restart.capPending {
		t.Fatal("offline restart", e)
	}
	old := w.capt
	bad := native
	bad.CompressionLevel = 9
	if syncCapture(w, &bad) == nil || w.capt != old {
		t.Fatal("invalid config replaced controller")
	}
	change := native
	change.CompressionLevel = 2
	fail = true
	if e := syncCapture(w, &change); e != nil || w.capt != old || !w.capPending {
		t.Fatal("transient config lost prior", e)
	}
	fail = false
	if e := syncCapture(w, &change); e != nil || w.capt == old || w.capPending {
		t.Fatal("identical retry did not work", e)
	}
	if e := syncCapture(w, nil); e != nil || w.capCfg.CompressionLevel != 2 {
		t.Fatal("omitted section reset settings", e)
	}
	disabled := config.CaptureConfig{StorageConfig: config.StorageConfig{Disabled: true}}
	if e := syncCapture(w, &disabled); e != nil || w.capt != nil {
		t.Fatal("explicit disable", e)
	}
	reset := config.CaptureConfig{StorageConfig: config.StorageConfig{Reset: true}}
	if e := syncCapture(w, &reset); e != nil || w.capt == nil || w.capCfg.StorageFormat != "" {
		t.Fatal("explicit reset", e)
	}
	w.observeCaptureTransport(channel.Transport{})
	if !w.capActivated {
		t.Fatal("downgrade erased activation; unsent objects must remain")
	}
}
func TestNativeEveryPushedStorageFieldMapped(t *testing.T) {
	s := config.StorageConfig{StorageFormat: "fev1", CompressionLevel: 3, BlockTargetBytes: 65536, MaxActiveSessions: 2, PacketQueuePackets: 3, MemoryBudgetBytes: 512 << 20, ScratchBudgetBytes: 64 << 20}
	v := captureConfig(Config{}, config.CaptureConfig{StorageConfig: s}, slog.Default())
	if v.Storage != s {
		t.Fatalf("push lost fields %+v", v.Storage)
	}
}

type nativeProgressSender struct{ out chan channel.Envelope }

func (s nativeProgressSender) Send(ctx context.Context, e channel.Envelope) error {
	select {
	case s.out <- e:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func TestNativeBlockedCaptureIOKeepsRunControlAndShutdownMoving(t *testing.T) {
	for _, stage := range []string{"factory", "proof", "recovery"} {
		t.Run(stage, func(t *testing.T) {
			w := storageWorker(t)
			ctx, stop := context.WithCancel(context.Background())
			w.base = ctx
			w.capJobStarted = false
			w.ready = make(chan struct{})
			w.live = map[string]struct{}{}
			w.caps = map[string]SessionCapture{}
			events := make(chan channel.Envelope, 64)
			w.sender.set(nativeProgressSender{events})
			entered := make(chan struct{})
			var once sync.Once
			block := func(ctx context.Context) error { once.Do(func() { close(entered) }); <-ctx.Done(); return ctx.Err() }
			w.capIO = func(ctx context.Context, p string) error {
				if stage == p {
					return block(ctx)
				}
				return nil
			}
			w.cfg.CaptureFactory = func(ctx context.Context, c capture.Config) (Capturer, error) {
				if stage == "factory" {
					return nil, block(ctx)
				}
				return &manifestLegacyCapturer{}, nil
			}
			w.mu.Lock()
			if e := w.applyGateLocked("synthetic-secret"); e != nil {
				t.Fatal(e)
			}
			w.capCompatible = true
			desired := config.CaptureConfig{}
			if stage == "proof" {
				desired.StorageFormat = "fev1"
			}
			if e := w.applyCaptureLocked(&desired); e != nil {
				t.Fatal(e)
			}
			w.mu.Unlock()
			cleanup := func() {
				stop()
				done := make(chan struct{})
				go func() { w.wg.Wait(); close(done) }()
				select {
				case <-done:
				case <-time.After(time.Second):
					t.Error("capture job did not stop")
				}
				w.ex.Shutdown()
				if w.ev != nil {
					w.ev.Close()
				}
			}
			defer cleanup()
			select {
			case <-entered:
			case <-time.After(time.Second):
				t.Fatal("fixture did not block", stage)
			}
			for i := 0; i < 2; i++ {
				id := fmt.Sprintf("synthetic-%d", i)
				env, e := channel.NewEnvelope(channel.TypeRun, id, exec.RunPayload{SessionID: id, Command: "printf synthetic", Mode: exec.ModeOneShot})
				if e != nil {
					t.Fatal(e)
				}
				returned := make(chan struct{})
				go func() { w.handle(ctx, env); w.handle(ctx, channel.Envelope{Type: "fixture-control"}); close(returned) }()
				select {
				case <-returned:
				case <-time.After(100 * time.Millisecond):
					t.Fatal("read dispatch blocked behind capture IO")
				}
			}
			exits := 0
			deadline := time.After(2 * time.Second)
			for exits < 2 {
				select {
				case e := <-events:
					if e.Type == channel.TypeExit {
						exits++
					}
				case <-deadline:
					t.Fatal("unrelated synthetic commands did not finish during blocked IO")
				}
			}
		})
	}
}
