package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	osexec "os/exec"
	"reflect"
	"time"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/capture"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/channel"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/config"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/exec"
)

// ErrCaptureUnavailable means live evidence capture cannot run on this host
// (it needs root and the nft binary). Commands still run, uncaptured.
var ErrCaptureUnavailable = errors.New("agent: live evidence capture is unavailable")

// handleConfig applies a config envelope and acknowledges it. A config the
// agent cannot apply is reported to the server and changes nothing.
func (w *worker) handleConfig(env channel.Envelope) {
	var p channel.ConfigPayload
	err := json.Unmarshal(env.Payload, &p)
	if err != nil {
		err = fmt.Errorf("bad config payload: %w", err)
	} else {
		err = w.apply(p)
	}
	ack := channel.ConfigAckPayload{OK: err == nil}
	if err != nil {
		ack.Error = err.Error()
		w.log.Warn("config rejected", "component", "fleet-agent", "err", err)
	}
	out, nerr := channel.NewEnvelope(channel.TypeConfigAck, env.ID, ack)
	if nerr == nil {
		ctx, cancel := context.WithTimeout(w.base, 10*time.Second)
		defer cancel()
		nerr = w.sender.Send(ctx, out)
	}
	if nerr != nil {
		w.log.Warn("send config ack", "component", "fleet-agent", "err", nerr)
	}
}

// apply puts a config payload into effect. It is the generic applier: each
// section of channel.ConfigPayload has one apply step, and a section that is
// absent is left alone. Applying the same payload again changes nothing, so the
// server may push on every connection.
func (w *worker) apply(p channel.ConfigPayload) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return errors.New("agent is shutting down")
	}
	// Capture first: a new executor's session hooks read the capturer.
	if err := w.applyCaptureLocked(p.Capture); err != nil {
		return err
	}
	return w.applyGateLocked(p.GateSecret)
}

// applyGateLocked installs the gate secret. The secret is fixed inside an
// exec.Gate, so a changed secret starts a new executor for new runs; the old
// one stays reachable until its sessions end.
func (w *worker) applyGateLocked(secret string) error {
	if secret == "" {
		if w.ex == nil {
			return errors.New("config carries no gate secret; commands stay disabled")
		}
		return nil // the section is absent: keep the current secret
	}
	if w.ex != nil && secret == w.secret {
		return nil
	}
	gate, err := exec.NewGate([]byte(secret), nil)
	if err != nil {
		return err
	}
	ex, err := exec.New(exec.Config{
		MachineID:      w.cfg.MachineID,
		Sender:         w.sender,
		Gate:           gate,
		CgroupRoot:     w.cfg.CgroupRoot,
		TermGrace:      w.cfg.TermGrace,
		Shell:          w.cfg.Shell,
		Logger:         w.log,
		OnSessionStart: w.sessionStart,
		OnSessionEnd:   w.sessionEnd,
	})
	if err != nil {
		return err
	}
	if w.ex != nil {
		w.retired = append(w.retired, w.ex)
		w.log.Info("gate secret changed; new commands use the new secret", "component", "fleet-agent")
	} else {
		w.log.Info("gate secret applied", "component", "fleet-agent")
	}
	w.ex, w.secret = ex, secret
	w.readyOnce.Do(func() { close(w.ready) })
	return nil
}

// applyCaptureLocked validates desired settings and schedules bounded work.
// It performs no capture storage, recovery, construction or controller closing.
func (w *worker) applyCaptureLocked(pushed *config.CaptureConfig) error {
	eff := w.cfg.Capture
	if w.capSet {
		eff = w.capDesired
	}
	if pushed != nil {
		eff = *pushed
		if eff.Reset {
			eff = w.cfg.Capture
		}
	}
	if err := eff.Validate(); err != nil {
		return err
	}
	if w.capSet && !w.capPending && reflect.DeepEqual(eff, w.capCfg) {
		return nil
	}
	w.capDesired = eff
	w.capSet = true
	w.capEpoch++
	w.capPending = true
	// A pending first native activation must not silently use the legacy policy.
	if eff.StorageConfig.Native() && !w.capCfg.StorageConfig.Native() && w.capt != nil {
		w.queueRetirementLocked()
	}
	if eff.Disabled {
		w.queueRetirementLocked()
	}
	w.scheduleCaptureLocked()
	w.log.Info("capture settings accepted; reconciliation pending", "desired", eff.StorageFormat, "active", w.capCfg.StorageFormat, "pending", true)
	return nil
}

// captureConfig maps the config-file/push shape to capture.Config.
func captureConfig(cfg Config, c config.CaptureConfig, log *slog.Logger) capture.Config {
	return capture.Config{
		Storage:       c.StorageConfig,
		DataDir:       cfg.DataDir,
		Machine:       cfg.MachineID,
		TrimThreshold: c.TrimThresholdBytes,
		Segment: capture.SegmentConfig{
			MaxBytes:         c.SegmentMaxBytes,
			MaxAge:           time.Duration(c.SegmentMaxAgeSeconds) * time.Second,
			DiskWarnPercent:  c.DiskWarnPercent,
			DiskPausePercent: c.DiskPausePercent,
		},
		Reflectors: c.Reflectors,
		NFLOGGroup: c.NFLOGGroup,
		Log:        log,
	}
}

// liveFactory is the default CaptureFactory: the real capture Controller, which
// binds nftables/NFLOG per session and so needs root and the nft binary. The
// capability is checked here, up front, so an unprivileged agent says so once
// instead of failing every session (and never starts the public-IP refresh).
func liveFactory(ctx context.Context, cfg capture.Config) (Capturer, error) {
	if !cfg.Storage.Native() && os.Geteuid() != 0 {
		return nil, fmt.Errorf("%w: needs root (CAP_NET_ADMIN)", ErrCaptureUnavailable)
	}
	if _, err := osexec.LookPath("nft"); !cfg.Storage.Native() && err != nil {
		return nil, fmt.Errorf("%w: the nft binary was not found", ErrCaptureUnavailable)
	}
	c, err := capture.NewController(cfg)
	if err != nil {
		return nil, err
	}
	if _, err := capture.EnsureEvidenceDir(cfg.DataDir, cfg.Machine); err != nil {
		return nil, err
	}
	c.Start(ctx)
	return liveCapturer{c}, nil
}

// liveCapturer adapts *capture.Controller to Capturer.
type liveCapturer struct{ c *capture.Controller }

func (l liveCapturer) Capture(sessionID, cgroupPath string) (SessionCapture, error) {
	sc, err := l.c.Capture(sessionID, cgroupPath)
	if err != nil {
		return nil, err
	}
	return sc, nil
}

func (l liveCapturer) CaptureWithMeta(sessionID, cgroupPath string, meta capture.SessionMeta) (SessionCapture, error) {
	sc, err := l.c.CaptureWithMeta(sessionID, cgroupPath, meta)
	if err != nil {
		return nil, err
	}
	return sc, nil
}

func (l liveCapturer) Close() { l.c.Close() }

func (l liveCapturer) PublicIPCache() *capture.PublicIPCache { return l.c.PublicIPCache() }

func (l liveCapturer) SetOnDiskState(fn func(capture.DiskStatus)) (capture.DiskStatus, bool) {
	return l.c.SetOnDiskState(fn)
}

func (l liveCapturer) CheckDisk() (capture.DiskStatus, error) { return l.c.CheckDisk() }

func (l liveCapturer) Retire() <-chan struct{} { return l.c.Retire() }

func (l liveCapturer) NativeStorage() bool { return l.c.NativeStorage() }
