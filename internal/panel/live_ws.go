package panel

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/coder/websocket"
)

const (
	liveHeartbeat      = 5 * time.Second
	liveAckDeadline    = 20 * time.Second
	liveMaxSubs        = 16
	liveControlBytes   = 4096
	liveQueuedBytes    = 2 << 20
	liveOutstandingMax = 2 << 20
	liveQueuedFrames   = 128
	liveLegacyFrames   = 128
	liveControlFrames  = 64
)

type liveControl struct {
	Type     string  `json:"type"`
	ID       string  `json:"id"`
	Stream   string  `json:"stream,omitempty"`
	Scope    string  `json:"scope,omitempty"`
	Epoch    string  `json:"epoch,omitempty"`
	Revision *uint64 `json:"revision,omitempty"`
}

func (m liveControl) valid() bool {
	if !liveToken(m.ID, 48) || len(m.Scope) > 160 {
		return false
	}
	switch m.Type {
	case "live_subscribe":
		return liveStreamName(m.Stream) && (m.Epoch == "" && m.Revision == nil ||
			liveToken(m.Epoch, 32) && m.Revision != nil)
	case "live_unsubscribe":
		return m.Stream == "" && m.Scope == "" && m.Epoch == "" && m.Revision == nil
	case "live_ack":
		return m.Stream == "" && m.Scope == "" && liveToken(m.Epoch, 32) && m.Revision != nil
	default:
		return false
	}
}

type liveHead struct {
	ID       string `json:"id"`
	Epoch    string `json:"epoch"`
	Revision uint64 `json:"revision"`
}

type liveReady struct {
	Type string `json:"type"`
	liveHead
	ReplayFrom *uint64 `json:"replay_from,omitempty"`
}

type livePatch struct {
	Type  string `json:"type"`
	ID    string `json:"id"`
	Epoch string `json:"epoch"`
	liveDelta
}

type liveErrorFrame struct {
	Type   string `json:"type"`
	ID     string `json:"id"`
	Reason string `json:"reason"`
	Status int    `json:"status,omitempty"`
}

type liveOutbound struct {
	listener *liveListener
	frame    []byte
	head     *liveHead
	patch    bool
	reset    bool
}

type liveQueue struct {
	mu     sync.Mutex
	frames chan liveOutbound
	bytes  int
	lagged chan struct{}
	once   sync.Once
}

func (q *liveQueue) enqueue(value any, item liveOutbound) {
	frame, err := json.Marshal(value)
	q.mu.Lock()
	defer q.mu.Unlock()
	if err == nil && len(frame) <= liveMaxFrameBytes && q.bytes+len(frame) <= liveQueuedBytes {
		item.frame = frame
		select {
		case q.frames <- item:
			q.bytes += len(frame)
			return
		default:
		}
	}
	q.once.Do(func() { close(q.lagged) })
}

func (q *liveQueue) received(f liveOutbound) {
	q.mu.Lock()
	q.bytes -= len(f.frame)
	q.mu.Unlock()
}

type liveListener struct {
	id      string
	queue   *liveQueue
	p       *liveProjection
	release func()
	resetAt bool // under projection lock
}

func (s *liveListener) patch(epoch string, d liveDelta) {
	if !s.resetAt {
		head := liveHead{ID: s.id, Epoch: epoch, Revision: d.Revision}
		s.queue.enqueue(livePatch{"live_patch", s.id, epoch, d}, liveOutbound{listener: s, head: &head, patch: true})
	}
}

func (s *liveListener) reset(reason string) {
	if !s.resetAt {
		s.resetAt = true
		s.queue.enqueue(liveErrorFrame{Type: "live_reset", ID: s.id, Reason: reason}, liveOutbound{listener: s, reset: true})
	}
}

func (s *liveListener) close() {
	s.p.mu.Lock()
	delete(s.p.listeners, s)
	if len(s.p.listeners) == 0 && s.p.stop != nil {
		s.p.stop()
		s.p.stop = nil
	}
	s.p.mu.Unlock()
	s.release()
}

type liveSent struct {
	listener *liveListener
	head     *liveHead
	ack      uint64
	pending  []livePending
}

type livePending struct {
	revision uint64
	bytes    int
	sent     time.Time
}

type liveSocket struct {
	reg      *liveRegistry
	request  *http.Request
	queue    *liveQueue
	subs     map[string]*liveSent
	outBytes int
}

func (s *server) wsLiveEvents(c *websocket.Conn, r *http.Request) {
	legacy := s.be.Bus().SubscribeBounded(nil, liveLegacyFrames)
	defer legacy.Close()

	c.SetReadLimit(liveControlBytes)
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	controls := make(chan liveControl, liveControlFrames)
	bad := make(chan struct{})
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		readLiveControls(ctx, c, controls, bad, cancel)
	}()
	defer func() {
		_ = c.CloseNow()
		<-readerDone
	}()
	live := liveSocket{
		reg: s.streams, request: r, subs: make(map[string]*liveSent),
		queue: &liveQueue{frames: make(chan liveOutbound, liveQueuedFrames), lagged: make(chan struct{})},
	}
	defer func() {
		for id := range live.subs {
			live.remove(id)
		}
	}()
	streams := make(map[string]string, len(live.reg.streams))
	for name, source := range live.reg.streams {
		streams[name] = source.kind()
	}
	hello := map[string]any{"type": "hello", "live": map[string]any{
		"version": liveVersion, "streams": streams, "session": liveSession(r),
		"heartbeat_ms": liveHeartbeat.Milliseconds(),
	}}
	if err := writeJSONFrame(ctx, c, hello); err != nil {
		return
	}

	beat := time.NewTicker(liveHeartbeat)
	defer beat.Stop()
	for {
		if legacy.Dropped() {
			_ = c.Close(websocket.StatusTryAgainLater, "legacy events lagging")
			return
		}
		select {
		case <-live.queue.lagged:
			_ = c.Close(websocket.StatusTryAgainLater, "live queue overflow")
			return
		default:
		}
		select {
		case <-ctx.Done():
			return
		case <-bad:
			_ = c.Close(websocket.StatusPolicyViolation, "invalid live control")
			return
		case <-live.queue.lagged:
			_ = c.Close(websocket.StatusTryAgainLater, "live queue overflow")
			return
		case control := <-controls:
			if !live.control(control) {
				_ = c.Close(websocket.StatusPolicyViolation, "invalid live control")
				return
			}
		case f := <-live.queue.frames:
			live.queue.received(f)
			if err := live.write(ctx, c, f); err != nil {
				if errors.Is(err, errLiveLimit) {
					_ = c.Close(websocket.StatusTryAgainLater, "live acknowledgements lagging")
				}
				return
			}
		case ev, ok := <-legacy.C:
			if !ok {
				_ = c.Close(websocket.StatusTryAgainLater, "legacy events lagging")
				return
			}
			msg, send := toEventMsg(ev)
			if send {
				b, err := json.Marshal(msg)
				if err != nil || len(b) > liveMaxFrameBytes {
					_ = c.Close(websocket.StatusTryAgainLater, "legacy frame exceeds limit")
					return
				}
				if err := writeLiveFrame(ctx, c, b); err != nil {
					return
				}
			}
		case now := <-beat.C:
			if !live.heartbeat(ctx, c, now) {
				return
			}
		}
	}
}

func readLiveControls(ctx context.Context, c *websocket.Conn, controls chan<- liveControl, bad chan<- struct{}, cancel context.CancelFunc) {
	for {
		kind, data, err := c.Read(ctx)
		if err != nil {
			cancel()
			return
		}
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.DisallowUnknownFields()
		var control liveControl
		if kind != websocket.MessageText || dec.Decode(&control) != nil || !control.valid() {
			close(bad)
			return
		}
		if _, err := dec.Token(); !errors.Is(err, io.EOF) {
			close(bad)
			return
		}
		select {
		case controls <- control:
		case <-ctx.Done():
			return
		default:
			// The reader must keep handling pong frames while the sole
			// writer is waiting for one. Disconnect on control overflow.
			cancel()
			return
		}
	}
}

func (s *liveSocket) control(m liveControl) bool {
	switch m.Type {
	case "live_subscribe":
		if s.subs[m.ID] != nil {
			return false
		}
		s.subscribe(m)
	case "live_ack":
		sub := s.subs[m.ID]
		if sub == nil || sub.head == nil {
			// Acknowledgements already in flight can trail a reset.
			return true
		}
		if sub.head.Epoch != m.Epoch || *m.Revision > sub.head.Revision {
			return false
		}
		if *m.Revision > sub.ack {
			sub.ack = *m.Revision
			for len(sub.pending) > 0 && sub.pending[0].revision <= sub.ack {
				s.outBytes -= sub.pending[0].bytes
				sub.pending = sub.pending[1:]
			}
			if len(sub.pending) == 0 {
				sub.pending = nil
			}
		}
	case "live_unsubscribe":
		s.remove(m.ID)
	}
	return true
}

func (s *liveSocket) subscribe(m liveControl) {
	source, key, status := s.reg.resolve(s.request, m.Stream, m.Scope)
	fail := func(status int, reason string) {
		s.queue.enqueue(liveErrorFrame{Type: "live_error", ID: m.ID, Status: status, Reason: reason}, liveOutbound{})
	}
	if status != http.StatusOK {
		fail(status, "scope_unavailable")
		return
	}
	if len(s.subs) >= liveMaxSubs {
		fail(429, "subscription_limit")
		return
	}
	p, release, err := s.reg.acquire(source, key)
	if err != nil {
		fail(503, "stream_busy")
		return
	}
	p.mu.Lock()
	if err := p.sync(); err != nil {
		p.mu.Unlock()
		release()
		fail(503, "source_unavailable")
		return
	}
	sub := &liveListener{id: m.ID, queue: s.queue, p: p, release: release}
	p.listeners[sub] = struct{}{}
	s.subs[m.ID] = &liveSent{listener: sub}
	head := liveHead{ID: m.ID, Epoch: p.epoch, Revision: p.revision}
	ready := liveReady{Type: "live_ready", liveHead: head}
	var replay []liveDelta
	if m.Revision != nil {
		if chain, ok := p.replayFrom(m.Epoch, *m.Revision); ok {
			replay = chain
			ready.ReplayFrom = m.Revision
			head.Revision = *m.Revision
		}
	}
	s.queue.enqueue(ready, liveOutbound{listener: sub, head: &head})
	for _, d := range replay {
		sub.patch(p.epoch, d)
	}
	if p.stop == nil {
		ctx, cancel := context.WithCancel(context.Background())
		p.stop = cancel
		go p.run(ctx)
	}
	p.mu.Unlock()
}

func (s *liveSocket) remove(id string) {
	if sub := s.subs[id]; sub != nil {
		delete(s.subs, id)
		for _, f := range sub.pending {
			s.outBytes -= f.bytes
		}
		sub.listener.close()
	}
}

func (s *liveSocket) write(ctx context.Context, c *websocket.Conn, f liveOutbound) error {
	var sub *liveSent
	if f.listener != nil {
		sub = s.subs[f.listener.id]
		if sub == nil || sub.listener != f.listener {
			return nil
		}
	}
	if f.patch && s.outBytes+len(f.frame) > liveOutstandingMax {
		return errLiveLimit
	}
	if err := writeLiveFrame(ctx, c, f.frame); err != nil {
		return err
	}
	if f.reset {
		s.remove(f.listener.id)
	} else if f.head != nil {
		sub.head = f.head
		if f.patch {
			sub.pending = append(sub.pending, livePending{f.head.Revision, len(f.frame), time.Now()})
			s.outBytes += len(f.frame)
		}
	}
	return nil
}

func (s *liveSocket) heartbeat(ctx context.Context, c *websocket.Conn, now time.Time) bool {
	heads := make([]liveHead, 0, len(s.subs))
	for _, sub := range s.subs {
		if len(sub.pending) != 0 && now.Sub(sub.pending[0].sent) >= liveAckDeadline {
			_ = c.Close(websocket.StatusTryAgainLater, "live acknowledgement deadline")
			return false
		}
		if sub.head != nil {
			heads = append(heads, *sub.head)
		}
	}
	// These are writer heads, so preceding patches always precede the
	// heartbeat on the wire, even when the projection has queued more.
	if err := writeJSONFrame(ctx, c, map[string]any{"type": "live_heartbeat", "heads": heads}); err != nil {
		return false
	}
	pingCtx, cancel := context.WithTimeout(ctx, liveHeartbeat)
	defer cancel()
	return c.Ping(pingCtx) == nil
}

func writeLiveFrame(ctx context.Context, c *websocket.Conn, b []byte) error {
	ctx, cancel := context.WithTimeout(ctx, wsWriteTimeout)
	defer cancel()
	return c.Write(ctx, websocket.MessageText, b)
}
