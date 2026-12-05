package agent

import (
	"context"
	"reflect"
	"time"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/capture"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/channel"
)

type captureRetirement struct {
	c    Capturer
	stop context.CancelFunc
}

func (w *worker) queueRetirementLocked() {
	if w.capt == nil {
		return
	}
	w.capCleanup = append(w.capCleanup, captureRetirement{w.capt, w.capStop})
	w.capt = nil
	w.capStop = nil
}

// All durable I/O, recovery, construction and closing is owned by ONE bounded
// job. Network dispatch only sets state and coalesces one wake-up token.
func (w *worker) scheduleCaptureLocked() {
	if w.closed {
		return
	}
	if w.capWake == nil {
		w.capWake = make(chan struct{}, 1)
	}
	if !w.capJobStarted {
		w.capJobStarted = true
		w.startCaptureRepliesLocked()
		ctx := w.base
		w.wg.Add(1)
		go func() {
			defer w.wg.Done()
			defer w.cleanupCaptureRetirements()
			timer := time.NewTicker(time.Second)
			defer timer.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-w.capWake:
				case <-timer.C:
				}
				if ctx.Err() != nil {
					return
				}
				w.reconcileCapture(ctx)
			}
		}()
	}
	select {
	case w.capWake <- struct{}{}:
	default:
	}
}
func (w *worker) observeCaptureTransport(t channel.Transport) {
	w.mu.Lock()
	w.capCompatible = t.Binary
	if w.capPending {
		w.scheduleCaptureLocked()
	}
	w.mu.Unlock()
}
func (w *worker) cleanupCaptureRetirements() {
	w.mu.Lock()
	pending := w.capCleanup
	w.capCleanup = nil
	w.mu.Unlock()
	for _, r := range pending {
		w.retireCapture(r)
	}
}
func (w *worker) retireCapture(r captureRetirement) {
	// Cancellation only stops source-controller watchers. Native durable writers
	// have their own context and drain independently at session stop.
	if r.stop != nil {
		r.stop()
	}
	if retire, ok := r.c.(interface{ Retire() <-chan struct{} }); ok {
		done := retire.Retire()
		select {
		case <-done:
			return
		default:
		}
		w.mu.Lock()
		w.retCapt = append(w.retCapt, r.c)
		closed := w.closed
		w.mu.Unlock()
		if !closed {
			w.wg.Add(1)
			go func() {
				defer w.wg.Done()
				select {
				case <-done:
				case <-w.base.Done():
					return
				}
				w.mu.Lock()
				defer w.mu.Unlock()
				for i, c := range w.retCapt {
					if c == r.c {
						w.retCapt = append(w.retCapt[:i], w.retCapt[i+1:]...)
						break
					}
				}
			}()
		}
	} else {
		w.mu.Lock()
		w.retCapt = append(w.retCapt, r.c)
		w.mu.Unlock()
	}
}
func (w *worker) reconcileCapture(life context.Context) {
	w.cleanupCaptureRetirements()
	ctx, cancel := context.WithTimeout(life, 30*time.Second)
	defer cancel()
	if w.capIO != nil {
		if e := w.capIO(ctx, "recovery"); e != nil {
			return
		}
	}
	if !w.ensureNativeRecovery(ctx) {
		return
	}
	w.mu.Lock()
	epoch, desired, set := w.capEpoch, w.capDesired, w.capSet
	compatible, activated := w.capCompatible, w.capActivated
	pending := w.capPending
	w.mu.Unlock()
	if !set || !pending {
		return
	}
	if desired.Disabled {
		w.mu.Lock()
		if epoch == w.capEpoch {
			w.capCfg = desired
			w.capTried = true
			w.capPending = false
		}
		w.mu.Unlock()
		return
	}
	if desired.StorageConfig.Native() && !activated {
		if w.capIO != nil {
			if e := w.capIO(ctx, "proof"); e != nil {
				return
			}
		}
		ok, e := capture.NativeActivated(capture.EvidenceMachineDir(w.cfg.DataDir, w.cfg.MachineID), w.cfg.MachineID)
		if e != nil {
			w.log.Error("capture activation proof rejected", "err", e)
			return
		}
		activated = ok
		if !activated && compatible {
			if e = capture.ActivateNative(ctx, capture.EvidenceMachineDir(w.cfg.DataDir, w.cfg.MachineID), w.cfg.MachineID); e != nil {
				w.log.Error("capture activation proof pending", "err", e)
				return
			}
			activated = true
		}
		if !activated {
			w.log.Debug("capture pending compatible receiver", "desired", "fev1", "active", "disabled")
			return
		}
	}
	cfg := captureConfig(w.cfg, desired, w.log)
	cfg.Resources = w.capResources
	controllerCtx, stopController := context.WithCancel(life)
	interrupt := context.AfterFunc(ctx, stopController)
	c, e := w.cfg.CaptureFactory(controllerCtx, cfg)
	interrupt()
	if e != nil {
		stopController()
		w.log.Warn("capture settings pending retry", "desired", desired.StorageFormat, "err", e)
		return
	}
	if ctx.Err() != nil {
		stopController()
		c.Close()
		return
	}
	w.mu.Lock()
	if w.closed || epoch != w.capEpoch || !reflect.DeepEqual(desired, w.capDesired) {
		w.mu.Unlock()
		stopController()
		c.Close()
		return
	}
	w.capActivated = activated
	w.queueRetirementLocked()
	w.capt = c
	w.capStop = stopController
	w.capCfg = desired
	w.capTried = true
	w.capPending = false
	w.capResources.Configure(desired.StorageConfig)
	// Reporter binding itself performs no blocking storage or controller close.
	w.bindPublicIP(c)
	w.bindDiskState(c)
	w.mu.Unlock()
	w.cleanupCaptureRetirements()
	w.log.Info("capture settings active", "desired", desired.StorageFormat, "active", desired.StorageFormat, "pending", false)
}

func (w *worker) startCaptureRepliesLocked() {
	w.capReplies = make(chan channel.Envelope, 4)
	ctx := w.base
	w.wg.Add(1)
	go func() {
		defer w.wg.Done()
		for {
			select {
			case <-ctx.Done():
				return
			case env := <-w.capReplies:
				sendCtx, cancel := context.WithTimeout(ctx, time.Second)
				_ = w.sender.Send(sendCtx, env)
				cancel()
			}
		}
	}()
}
