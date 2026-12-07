package fleettest

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/channel"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/exec"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/registry"
)

const loopbackTestTimeout = 3 * time.Second

func waitLoopbackTest(t *testing.T, done <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(loopbackTestTimeout):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func newTestLoopback(t *testing.T, h channel.Handler) (*Loopback, *link) {
	t.Helper()
	gate, err := exec.NewGate([]byte("loopback-test-key"), []string{`DANGER`})
	if err != nil {
		t.Fatal(err)
	}
	l := NewLoopback(gate)
	k, err := l.Factory()(registry.Machine{ID: "test-agent"}, h)
	if err != nil {
		t.Fatal(err)
	}
	return l, k.(*link)
}

func loopbackEnvelope(t *testing.T, typ, id string, payload any) channel.Envelope {
	t.Helper()
	env, err := channel.NewEnvelope(typ, id, payload)
	if err != nil {
		t.Fatal(err)
	}
	return env
}

func TestLoopbackRejectsSendsAfterShutdown(t *testing.T) {
	l, k := newTestLoopback(t, func(context.Context, channel.Envelope) {})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	done := make(chan struct{})
	go func() { _ = k.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); waitLoopbackTest(t, done, "link cleanup") })
	env := channel.Envelope{Type: channel.TypeResize}
	if err := k.Send(ctx, env); err != nil {
		t.Fatalf("online Send: %v", err)
	}
	l.SetOnline("test-agent", false)
	if k.Online() {
		t.Fatal("offline link reports online")
	}
	if err := k.Send(ctx, env); !errors.Is(err, channel.ErrNotConnected) {
		t.Fatalf("offline Send = %v", err)
	}
	l.SetOnline("test-agent", true)
	if !k.Online() {
		t.Fatal("reconnected link reports offline")
	}
	if err := k.Send(ctx, env); err != nil {
		t.Fatalf("reconnected Send: %v", err)
	}
	cancel()
	waitLoopbackTest(t, done, "link shutdown")
	// Use a real run envelope: rejection must happen at link admission.
	env = loopbackEnvelope(t, channel.TypeRun, exec.NewSessionID(), exec.RunPayload{Command: "true"})
	if err := k.Send(context.Background(), env); !errors.Is(err, channel.ErrNotConnected) {
		t.Fatalf("Send after shutdown = %v", err)
	}
	for _, up := range []bool{false, true} {
		l.SetOnline("test-agent", up)
		if got := k.Online(); got != up {
			t.Errorf("Online = %v, want %v", got, up)
		}
		if err := k.Send(context.Background(), env); !errors.Is(err, channel.ErrNotConnected) {
			t.Fatalf("Send after shutdown and SetOnline(%v) = %v", up, err)
		}
	}
}

func TestLoopbackPTYInputRefusalCallback(t *testing.T) {
	running, refused, exited := make(chan struct{}, 1), make(chan struct{}, 1), make(chan struct{}, 1)
	_, k := newTestLoopback(t, func(_ context.Context, env channel.Envelope) {
		if env.Type == channel.TypeExit {
			exited <- struct{}{}
		}
		if env.Type == channel.TypeState {
			var state exec.StatePayload
			if json.Unmarshal(env.Payload, &state) == nil {
				switch state.State {
				case exec.StateRunning:
					running <- struct{}{}
				case exec.StateRefused:
					refused <- struct{}{}
				}
			}
		}
	})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	done := make(chan struct{})
	go func() { _ = k.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); waitLoopbackTest(t, done, "PTY and link cleanup") })
	id := exec.NewSessionID()
	if err := k.Send(ctx, loopbackEnvelope(t, channel.TypeRun, id, exec.RunPayload{
		SessionID: id, Mode: exec.ModePTY, Command: "/bin/sh",
	})); err != nil {
		t.Fatal(err)
	}
	waitLoopbackTest(t, running, "PTY running callback")
	env := loopbackEnvelope(t, channel.TypeInput, id, exec.InputPayload{
		SessionID: id, Data: []byte("echo DANGER\n"),
	})
	sent := make(chan struct{})
	var sendErr error
	go func() { sendErr = k.Send(ctx, env); close(sent) }()
	// Handle sends the refusal synchronously through agentSide.Send, which
	// re-acquires k.mu. Holding k.mu across Handle would deadlock this call.
	t.Cleanup(func() { waitLoopbackTest(t, sent, "input sender cleanup") })
	waitLoopbackTest(t, refused, "synchronous refusal callback")
	waitLoopbackTest(t, sent, "input Send return")
	if sendErr != nil {
		t.Fatal(sendErr)
	}
	cancel()
	waitLoopbackTest(t, done, "PTY shutdown with exit delivery")
	waitLoopbackTest(t, exited, "PTY exit callback")
}
