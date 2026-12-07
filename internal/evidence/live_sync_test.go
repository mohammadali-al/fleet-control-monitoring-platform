package evidence

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/channel"
	f "github.com/mohammadali-al/fleet-control-monitoring-platform/internal/evidenceformat"
	st "github.com/mohammadali-al/fleet-control-monitoring-platform/internal/evidencestore"
	fx "github.com/mohammadali-al/fleet-control-monitoring-platform/internal/evidencestore/testfixture"
)

func TestArchiveOnDiskChangeTransitionsAndCheckIntake(t *testing.T) {
	var pct atomic.Int64
	pct.Store(50)
	arch, err := OpenArchive(t.TempDir(), ArchiveOptions{
		DiskUsage: func(string) (float64, error) {
			return float64(pct.Load()), nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var events []struct {
		state DiskState
		pct   float64
	}
	arch.OnDiskChange(func(state DiskState, used float64) {
		mu.Lock()
		events = append(events, struct {
			state DiskState
			pct   float64
		}{state, used})
		mu.Unlock()
	})

	// Initial baseline sample at 50% (DiskOK): no spurious transition.
	if err := arch.CheckIntake(); err != nil {
		t.Fatalf("initial CheckIntake = %v", err)
	}
	// Repeating 50% does not fire again.
	if err := arch.CheckIntake(); err != nil {
		t.Fatalf("repeat CheckIntake = %v", err)
	}
	// Rising to 91% (DiskPaused) publishes immediately from CheckIntake.
	pct.Store(91)
	if err := arch.CheckIntake(); err != ErrIntakePaused {
		t.Fatalf("paused CheckIntake = %v, want ErrIntakePaused", err)
	}
	// Recovering to 70% (DiskOK) publishes recovery.
	pct.Store(70)
	if err := arch.CheckIntake(); err != nil {
		t.Fatalf("recovered CheckIntake = %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(events) != 2 {
		t.Fatalf("disk events = %+v, want 2 transitions (paused, ok)", events)
	}
	if events[0].state != DiskPaused || events[0].pct != 91 {
		t.Errorf("first transition = %+v, want paused 91", events[0])
	}
	if events[1].state != DiskOK || events[1].pct != 70 {
		t.Errorf("second transition = %+v, want ok 70", events[1])
	}
}

func TestSyncerOnPushAcceptCoversBinaryPendingOffer(t *testing.T) {
	arch, err := OpenArchive(t.TempDir(), ArchiveOptions{})
	if err != nil {
		t.Fatal(err)
	}
	agDir := t.TempDir()
	o, row := fx.Segment(t, agDir, "m1", "s-bin", 1, []byte("binary payload"))
	fx.Manifest(t, agDir, "m1", []f.Fields{row})
	fx.Session(t, agDir, "m1", "s-bin", 1, true, []st.Object{o})

	var token [32]byte
	copy(token[:], []byte("binary-transport-token-123456789"))
	tr := channel.Transport{Binary: true, Token: token}

	var ag *Agent
	var syncer *Syncer
	ag, err = NewAgent(AgentConfig{
		Machine: "m1",
		Dir:     agDir,
		Idle:    func() bool { return true },
		Sender: senderFunc(func(ctx context.Context, env channel.Envelope) error {
			env.Transport = tr
			syncer.Handle(ctx, env)
			return nil
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ag.Close)

	var accepted atomic.Int32
	doneCh := make(chan pushOutcome, 2)
	syncer, err = NewSyncer(SyncerConfig{
		Machine: "m1",
		Archive: arch,
		Sender: senderFunc(func(ctx context.Context, env channel.Envelope) error {
			env.Transport = tr
			ag.Handle(ctx, env)
			return nil
		}),
		OnPushAccept: func() func(Result, error) {
			accepted.Add(1)
			return func(res Result, err error) {
				doneCh <- pushOutcome{res, err}
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Send an idle manifest offer with binary_pending=true, simulating an agent
	// whose binary inventory had to be pulled via s.pull(ctx).
	payload, _ := json.Marshal(ManifestMsg{Machine: "m1", BinaryPending: true})
	syncer.Handle(context.Background(), channel.Envelope{
		Type:      channel.TypeEvManifest,
		ID:        "push-bin-1",
		Payload:   payload,
		Transport: tr,
	})
	if accepted.Load() != 1 {
		t.Fatalf("OnPushAccept count = %d, want 1", accepted.Load())
	}
	select {
	case out := <-doneCh:
		if out.err != nil || len(out.res.Fetched) == 0 {
			t.Fatalf("binary_pending completion = %+v", out)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for binary_pending completion callback")
	}

	// Also verify direct TypeEvInventory idle offer uses OnPushAccept + completion.
	agDir2 := t.TempDir()
	o2, row2 := fx.Segment(t, agDir2, "m2", "s-bin2", 1, []byte("binary payload 2"))
	fx.Manifest(t, agDir2, "m2", []f.Fields{row2})
	arch2, err := OpenArchive(t.TempDir(), ArchiveOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var ag2 *Agent
	var syncer2 *Syncer
	ag2, err = NewAgent(AgentConfig{
		Machine: "m2",
		Dir:     agDir2,
		Idle:    func() bool { return true },
		Sender: senderFunc(func(ctx context.Context, env channel.Envelope) error {
			env.Transport = tr
			syncer2.Handle(ctx, env)
			return nil
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ag2.Close)

	var accepted2 atomic.Int32
	doneCh2 := make(chan pushOutcome, 2)
	syncer2, err = NewSyncer(SyncerConfig{
		Machine: "m2",
		Archive: arch2,
		Sender: senderFunc(func(ctx context.Context, env channel.Envelope) error {
			env.Transport = tr
			ag2.Handle(ctx, env)
			return nil
		}),
		OnPushAccept: func() func(Result, error) {
			accepted2.Add(1)
			return func(res Result, err error) {
				doneCh2 <- pushOutcome{res, err}
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	inv, _ := channel.NewEnvelope(channel.TypeEvInventory, "push-inv-1", inventoryMsg{
		Machine:    "m2",
		Connection: hex.EncodeToString(tr.Token[:]),
		Objects:    []st.Object{o2},
	})
	inv.Transport = tr
	// Inventory expects manifest object too; expect error or completion callback fired.
	syncer2.Handle(context.Background(), inv)
	if accepted2.Load() != 1 {
		t.Fatalf("OnPushAccept inventory count = %d, want 1", accepted2.Load())
	}
	select {
	case <-doneCh2:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for TypeEvInventory completion callback")
	}
}
