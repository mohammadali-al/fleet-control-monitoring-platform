package capture

import (
	"errors"
	"fmt"
	"time"
)

func (c *Controller) admit() (int, func(), error) {
	c.lifeMu.Lock()
	defer c.lifeMu.Unlock()
	if c.retired {
		return 0, nil, ErrAdmission
	}
	g, release, e := c.cfg.Resources.acquire(c.cfg.Storage, c.cfg.NFLOGGroup)
	if e != nil {
		return 0, nil, e
	}
	c.active++
	return g, func() {
		release()
		c.lifeMu.Lock()
		c.active--
		if c.retired && c.active == 0 {
			c.Close()
			close(c.drained)
		}
		c.lifeMu.Unlock()
	}, nil
}

// Retire prevents new sessions and closes refresh/watchers as soon as the last drains.
func (c *Controller) Retire() <-chan struct{} {
	c.lifeMu.Lock()
	defer c.lifeMu.Unlock()
	if !c.retired {
		c.retired = true
		if c.active == 0 {
			c.Close()
			close(c.drained)
		}
	}
	return c.drained
}
func (c *Controller) captureNative(id, path string, meta SessionMeta) (*SessionCapture, error) {
	n, e := newNativeSession(c, id, meta)
	if e != nil {
		return nil, fmt.Errorf("capture: durable native start: %w", e)
	}
	group, release, e := c.admit()
	if e != nil {
		n.loss.Unavailable = true
		return nil, errors.Join(e, n.finish(time.Time{}))
	}
	src, e := c.newSource(path, group, c.log)
	if e != nil {
		release()
		n.loss.Unavailable = true
		return nil, errors.Join(e, n.finish(time.Time{}))
	}
	sc := &SessionCapture{SessionID: id, Meta: meta, native: n, release: release, src: src, resolver: c.resolver, trim: c.cfg.TrimThreshold, log: c.log, tick: min(c.cfg.Segment.MaxAge, 30*time.Second), done: make(chan struct{})}
	go sc.run()
	return sc, nil
}
func (sc *SessionCapture) nativeWrite(rec Record) error {
	n := sc.native
	if e := n.diskGuard(); e != nil {
		if errors.Is(e, ErrDiskPaused) {
			n.loss.Disk++
		} else {
			n.loss.Write++
		}
		return e
	}
	e := n.write(rec)
	if e != nil {
		n.loss.Write++
	}
	return e
}

func (c *Controller) NativeStorage() bool { return c.cfg.Storage.Native() }

func (n *nativeSession) diskGuard() error {
	fn := n.cfg.diskCheckNative
	var status DiskStatus
	var e error
	if fn != nil {
		status, e = fn()
	} else {
		status, e = CheckDisk(n.dir, n.cfg.Segment.DiskWarnPercent, n.cfg.Segment.DiskPausePercent)
	}
	if e != nil {
		return e
	}
	if n.cfg.diskNotifyNative != nil {
		n.cfg.diskNotifyNative(status)
	}
	if status.Status == DiskStatusCritical {
		return ErrDiskPaused
	}
	if status.Status == DiskStatusWarn {
		n.log.Warn("capture: native disk usage high", "used_percent", status.UsedPct)
	}
	return nil
}
