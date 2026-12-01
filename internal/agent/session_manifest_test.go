package agent

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/capture"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/channel"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/exec"
)

type manifestLegacyCapturer struct {
	id, cg string
	called bool
}

func (c *manifestLegacyCapturer) Capture(id, cg string) (SessionCapture, error) {
	c.id, c.cg, c.called = id, cg, true
	return nil, nil
}

func (*manifestLegacyCapturer) Close() {}

type manifestMetaCapturer struct {
	manifestLegacyCapturer
	meta capture.SessionMeta
}

func (c *manifestMetaCapturer) CaptureWithMeta(id, cg string, meta capture.SessionMeta) (SessionCapture, error) {
	c.id, c.cg, c.meta = id, cg, meta
	return nil, nil
}

func TestWorkerCapturePassesCommandMetadataForAllModes(t *testing.T) {
	for _, mode := range []string{exec.ModeOneShot, exec.ModePTY, exec.ModeReplica} {
		t.Run(mode, func(t *testing.T) {
			s := &exec.Session{ID: "fixture-session", Command: "probe example.test", User: "operator", Host: "worker-1", Mode: mode}
			if mode == exec.ModePTY {
				s.Command = "" // empty shell commands must still reach CaptureWithMeta
			}
			if mode == exec.ModeReplica {
				s.ManeuverID, s.RunID, s.ItemID, s.Replica = "mv-1", "run-1", "item-1", 2
			}
			c := &manifestMetaCapturer{}
			cg := filepath.Join(t.TempDir(), "fixture-cgroup")
			before := time.Now()
			if _, err := captureSession(c, s, cg); err != nil {
				t.Fatal(err)
			}
			if c.called {
				t.Fatal("metadata-capable capturer used legacy Capture")
			}
			m := c.meta
			if c.id != s.ID || c.cg != cg || m.Command != s.Command || m.User != s.User || m.Host != s.Host || m.Mode != mode ||
				m.ManeuverID != s.ManeuverID || m.RunID != s.RunID || m.ItemID != s.ItemID || m.Replica != s.Replica ||
				m.StartTime.Before(before) || m.StartTime.After(time.Now()) {
				t.Fatalf("capture metadata = %+v for session %+v", m, s)
			}
		})
	}
}

func TestWorkerCaptureFallsBackForLegacyCapturer(t *testing.T) {
	c := &manifestLegacyCapturer{}
	s := &exec.Session{ID: "fixture-session", Command: "probe", Mode: exec.ModeOneShot}
	cg := filepath.Join(t.TempDir(), "fixture-cgroup")
	if _, err := captureSession(c, s, cg); err != nil {
		t.Fatal(err)
	}
	if !c.called || c.id != s.ID || c.cg != cg {
		t.Fatalf("legacy capture = %+v", c)
	}
}

type manifestDiscardSender struct{}

func (manifestDiscardSender) Send(context.Context, channel.Envelope) error { return nil }

func TestWorkerCapturePreservesExecutorStartTime(t *testing.T) {
	gate, err := exec.NewGate([]byte("fixture-gate-key"), nil)
	if err != nil {
		t.Fatal(err)
	}
	c := &manifestMetaCapturer{}
	cg := filepath.Join(t.TempDir(), "fixture-cgroup")
	var sessionStart time.Time
	ex, err := exec.New(exec.Config{
		MachineID: "fixture", Host: "fixture-host", Gate: gate, Sender: manifestDiscardSender{},
		OnSessionStart: func(s *exec.Session) {
			sessionStart = s.Info().Start
			if _, err := captureSession(c, s, cg); err != nil {
				t.Error(err)
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer ex.Shutdown()
	ex.RunSync(exec.RunPayload{SessionID: "fixture-session", Command: "exit 0", User: "operator", Mode: exec.ModeOneShot})
	if sessionStart.IsZero() || !c.meta.StartTime.Equal(sessionStart) || c.meta.Command != "exit 0" {
		t.Fatalf("capture start %v != executor start %v (metadata %+v)", c.meta.StartTime, sessionStart, c.meta)
	}
}
