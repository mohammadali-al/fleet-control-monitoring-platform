// Package monitor is the server side of monitor data (architecture chapter 8):
// the stateful monitor jobs, and the flow that carries probe results from a
// monitor agent over the control channel into a time-series sink.
//
// Monitor data is a separate path from worker evidence logs: its own
// envelope types (mon-config, mon-data), its own storage interface, its own
// package.
package monitor

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/channel"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/probe"
)

// Flush timing (1 s default, clamped to 1-3 s) and delivery bounds (T-0090).
const (
	MinFlushInterval     = 1 * time.Second
	MaxFlushInterval     = 3 * time.Second
	DefaultFlushInterval = 1 * time.Second

	// DefaultMaxUnackedAge is the delivery time cap: when the oldest sample the
	// server has not confirmed (ACK) is older than this, the agent stops
	// probing and raises a "monitor stalled" state instead of buffering on.
	// A backlog this old means a real agent/server/store outage, not a blip.
	DefaultMaxUnackedAge = 10 * time.Minute
	// DefaultMaxBuffered is only the absolute memory ceiling, a safety net under
	// the time rule: reaching it also stalls (it never drops silently while
	// probing continues). At the fastest probe rate (300 ms) 100k results is
	// well over the 10-minute cap for dozens of targets.
	DefaultMaxBuffered = 100_000
	// DefaultMaxBatch bounds one mon-data envelope (well under the channel's
	// per-message cap).
	DefaultMaxBatch = 500
	// DefaultAckTimeout is how long the agent waits for the server's ack of one
	// batch before it re-sends it on the next flush.
	DefaultAckTimeout = 5 * time.Second
)

// Batch is the payload of a mon-data envelope: results in probe order. The
// agent identity is the channel's verified peer, never a field in the batch.
type Batch struct {
	// Seq numbers batches from this Flusher, starting at 1. A re-send carries
	// the same Seq, Session, Results and Sum as the original.
	Seq uint64 `json:"seq"`
	// Session identifies this Flusher's lifetime (a fresh random id per agent
	// process): Seq restarts at 1 with a new Session, so the server's
	// "already persisted" bookkeeping is per (agent, session).
	Session string `json:"session,omitempty"`
	// Sum is the hex SHA-256 over the canonical JSON encoding of Results
	// (see Checksum). The server verifies it before persisting and echoes it
	// in the ack.
	Sum     string         `json:"sum,omitempty"`
	Results []probe.Result `json:"results"`
}

// Checksum is the per-batch integrity digest: hex SHA-256 over the compact JSON
// encoding of the results (the same bytes that travel in the envelope; the
// server hashes the received bytes, so no re-encoding can disagree).
func Checksum(results []probe.Result) (string, error) {
	raw, err := json.Marshal(results)
	if err != nil {
		return "", err
	}
	return sumBytes(raw), nil
}

func sumBytes(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// SendFunc delivers one envelope to the main server. It returns an error
// (typically channel.ErrNotConnected) while the channel is down.
type SendFunc func(ctx context.Context, env channel.Envelope) error

// State is the Flusher's delivery health, reported through FlusherOptions.OnState.
type State struct {
	// Stalled is true while the delivery cap was breached and the flusher
	// wants probing stopped.
	Stalled bool
	Since   time.Time
	Reason  string
	// Pending is the number of results held un-acked, Oldest the capture time
	// of the oldest of them (zero when none).
	Pending int
	Oldest  time.Time
}

// FlusherOptions tunes a Flusher; zero values select the defaults.
type FlusherOptions struct {
	Interval time.Duration // flush period, clamped to 1-3 s; default 1 s
	// MaxBuffered is the absolute memory ceiling on un-acked results (a safety
	// net; the time cap is the primary rule).
	MaxBuffered int
	MaxBatch    int
	// MaxUnackedAge is the delivery time cap (default DefaultMaxUnackedAge).
	MaxUnackedAge time.Duration
	// AckTimeout bounds the wait for one batch's ack (default DefaultAckTimeout).
	AckTimeout time.Duration
	// OnState is called (from the flush goroutine, never under a lock) when the
	// flusher enters or leaves the stalled state. The agent stops/resumes
	// probing and reports the state to the server from it.
	OnState func(State)
	// Now replaces time.Now (tests).
	Now func() time.Time
}

// pendingBatch is a formed batch that has not been acknowledged yet. It is
// immutable once formed, so every re-send is byte-identical (same Seq, Sum).
type pendingBatch struct {
	seq     uint64
	sum     string
	results []probe.Result
}

type ackResult struct {
	ok  bool
	err string
}

type inflight struct {
	seq     uint64
	sum     string
	session string
	ch      chan ackResult
}

// Flusher is the monitor-agent half of the data flow. It collects probe
// results (Add is the probe engine's out callback) and sends them to the
// server every 1 s by default (clamped to 1-3 s), oldest first. A batch is
// retained until the server acknowledges it with a matching (Seq, Session,
// checksum) ACK, sent only after the batch is durably persisted: a successful
// channel send alone drops nothing. Unacknowledged batches are re-sent
// oldest-first on the next flush (and promptly after a reconnect); the server's
// Seq-skip and the sinks'
// capture-timestamp keys make re-sends idempotent.
//
// The backlog is bounded by time, not count: when the oldest un-acked sample is
// older than MaxUnackedAge the flusher reports a stalled State (the agent stops
// probing) and keeps delivering what it holds; it resumes when everything is
// acknowledged. Nothing is dropped silently.
type Flusher struct {
	send     SendFunc
	interval time.Duration
	maxBuf   int
	maxBatch int
	maxAge   time.Duration
	ackWait  time.Duration
	onState  func(State)
	now      func() time.Time
	session  string

	flushMu sync.Mutex // serialises flushes so batches stay ordered

	mu       sync.Mutex
	buf      []probe.Result  // results not yet formed into a batch
	pend     []*pendingBatch // formed, un-acked batches, oldest first
	seq      uint64
	dropped  uint64
	over     bool // the memory ceiling was reached
	stalled  bool
	since    time.Time
	reason   string
	inflight *inflight

	abort chan struct{} // interrupts an ack wait (reconnect)
	kick  chan struct{} // asks Run to flush now
}

// NewFlusher returns a Flusher sending through send.
func NewFlusher(send SendFunc, opt FlusherOptions) *Flusher {
	iv := opt.Interval
	if iv <= 0 {
		iv = DefaultFlushInterval
	}
	f := &Flusher{
		send:     send,
		interval: min(max(iv, MinFlushInterval), MaxFlushInterval),
		maxBuf:   opt.MaxBuffered,
		maxBatch: opt.MaxBatch,
		maxAge:   opt.MaxUnackedAge,
		ackWait:  opt.AckTimeout,
		onState:  opt.OnState,
		now:      opt.Now,
		session:  newSession(),
		abort:    make(chan struct{}, 1),
		kick:     make(chan struct{}, 1),
	}
	if f.maxBuf <= 0 {
		f.maxBuf = DefaultMaxBuffered
	}
	if f.maxBatch <= 0 {
		f.maxBatch = DefaultMaxBatch
	}
	if f.maxAge <= 0 {
		f.maxAge = DefaultMaxUnackedAge
	}
	if f.ackWait <= 0 {
		f.ackWait = DefaultAckTimeout
	}
	if f.now == nil {
		f.now = time.Now
	}
	return f
}

func newSession() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("s%x", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}

// Interval is the effective flush period.
func (f *Flusher) Interval() time.Duration { return f.interval }

// Session is this flusher's session id (carried in every batch).
func (f *Flusher) Session() string { return f.session }

// Add buffers one result. It never blocks on the network.
func (f *Flusher) Add(r probe.Result) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.buf = append(f.buf, r)
	f.capLocked()
}

// capLocked enforces the memory ceiling. Reaching it flags a stall (evaluated at
// the next flush); only if results keep arriving far past it (2x) is the
// oldest unbatched result dropped, and counted.
func (f *Flusher) capLocked() {
	total := f.pendingLocked()
	if total >= f.maxBuf {
		f.over = true
	}
	if over := total - 2*f.maxBuf; over > 0 {
		drop := min(over, len(f.buf))
		f.buf = append([]probe.Result(nil), f.buf[drop:]...)
		f.dropped += uint64(drop)
	}
}

func (f *Flusher) pendingLocked() int {
	n := len(f.buf)
	for _, b := range f.pend {
		n += len(b.results)
	}
	return n
}

// Pending is the number of results held and not yet acknowledged (buffered or
// sent-but-unconfirmed).
func (f *Flusher) Pending() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.pendingLocked()
}

// Dropped is the number of results discarded by the absolute safety-net
// ceiling. It stays zero in normal operation: the time cap stops probing
// long before.
func (f *Flusher) Dropped() uint64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.dropped
}

// Stalled reports the current delivery state.
func (f *Flusher) Stalled() State {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.stateLocked()
}

func (f *Flusher) stateLocked() State {
	st := State{Stalled: f.stalled, Since: f.since, Reason: f.reason, Pending: f.pendingLocked()}
	st.Oldest = f.oldestLocked()
	return st
}

// oldestLocked is the capture time of the oldest held result (zero if none or
// unstamped).
func (f *Flusher) oldestLocked() time.Time {
	if len(f.pend) > 0 {
		return f.pend[0].results[0].Time
	}
	if len(f.buf) > 0 {
		return f.buf[0].Time
	}
	return time.Time{}
}

// Reconnected tells the flusher the channel to the server was (re)established:
// a wait for an ack on the dead connection is abandoned and the oldest un-acked
// batch is re-sent right away.
func (f *Flusher) Reconnected() {
	select {
	case f.abort <- struct{}{}:
	default:
	}
	select {
	case f.kick <- struct{}{}:
	default:
	}
}

// HandleAck feeds a mon-data-ack from the server. An ack only counts when it
// matches the batch in flight on Seq, Session and checksum; anything else (a
// late ack of an earlier send, a mismatching echo) is ignored or treated as a
// NAK so the batch is re-sent.
func (f *Flusher) HandleAck(a channel.MonDataAckPayload) {
	f.mu.Lock()
	in := f.inflight
	f.mu.Unlock()
	if in == nil || a.Seq != in.seq || (a.Session != "" && a.Session != in.session) {
		return // stale or unknown: the batch is still held and will be re-sent if needed
	}
	res := ackResult{ok: a.OK, err: a.Error}
	if a.OK && a.Sum != in.sum {
		res = ackResult{err: "ack checksum does not match the batch sent"}
	}
	select {
	case in.ch <- res:
	default:
	}
}

// formLocked turns the unbatched results into immutable pending batches.
func (f *Flusher) formLocked() error {
	for len(f.buf) > 0 {
		n := min(len(f.buf), f.maxBatch)
		results := append([]probe.Result(nil), f.buf[:n]...)
		sum, err := Checksum(results)
		if err != nil {
			return err
		}
		f.buf = f.buf[n:]
		f.seq++
		f.pend = append(f.pend, &pendingBatch{seq: f.seq, sum: sum, results: results})
	}
	f.buf = nil
	return nil
}

// Flush sends every held batch, oldest first, waiting for each one's ack. A
// batch leaves the buffer only on a matching OK ack; on a send error, an
// ack timeout, or a NAK Flush stops and returns the error, and the next Flush
// re-sends from that batch.
func (f *Flusher) Flush(ctx context.Context) error {
	f.flushMu.Lock()
	defer f.flushMu.Unlock()
	defer f.evaluate()
	for {
		f.mu.Lock()
		if err := f.formLocked(); err != nil {
			f.mu.Unlock()
			return err
		}
		if len(f.pend) == 0 {
			f.mu.Unlock()
			return nil
		}
		pb := f.pend[0]
		in := &inflight{seq: pb.seq, sum: pb.sum, session: f.session, ch: make(chan ackResult, 1)}
		f.inflight = in
		f.mu.Unlock()

		err := f.sendBatch(ctx, pb, in)

		f.mu.Lock()
		f.inflight = nil
		if err == nil && len(f.pend) > 0 && f.pend[0] == pb {
			f.pend = f.pend[1:]
		}
		f.mu.Unlock()
		if err != nil {
			return err
		}
	}
}

func (f *Flusher) sendBatch(ctx context.Context, pb *pendingBatch, in *inflight) error {
	env, err := channel.NewEnvelope(channel.TypeMonData, fmt.Sprintf("mon-%d", pb.seq),
		Batch{Seq: pb.seq, Session: f.session, Sum: pb.sum, Results: pb.results})
	if err != nil {
		return err
	}
	// Drop a stale abort signal from before this send.
	select {
	case <-f.abort:
	default:
	}
	if err := f.send(ctx, env); err != nil {
		return err
	}
	timer := time.NewTimer(f.ackWait)
	defer timer.Stop()
	select {
	case res := <-in.ch:
		if res.ok {
			return nil
		}
		return fmt.Errorf("monitor: server rejected batch %d: %s", pb.seq, res.err)
	case <-timer.C:
		return fmt.Errorf("monitor: no ack for batch %d within %v", pb.seq, f.ackWait)
	case <-f.abort:
		return fmt.Errorf("monitor: reconnected while waiting for the ack of batch %d", pb.seq)
	case <-ctx.Done():
		return ctx.Err()
	}
}

// evaluate applies the time cap and the ceiling and fires OnState on a change.
func (f *Flusher) evaluate() {
	f.mu.Lock()
	was := f.stalled
	now := f.now()
	pending := f.pendingLocked()
	oldest := f.oldestLocked()
	switch {
	case pending == 0:
		f.stalled, f.over, f.reason = false, false, ""
	case !f.stalled:
		if !oldest.IsZero() && now.Sub(oldest) > f.maxAge {
			f.stalled, f.since = true, now
			f.reason = fmt.Sprintf("the server has not confirmed data for more than %v", f.maxAge)
		} else if f.over {
			f.stalled, f.since = true, now
			f.reason = fmt.Sprintf("the unconfirmed backlog reached %d results", f.maxBuf)
		}
	}
	changed := f.stalled != was
	st := f.stateLocked()
	f.mu.Unlock()
	if changed && f.onState != nil {
		f.onState(st)
	}
}

// Run flushes every Interval (and right after Reconnected) until ctx is done,
// then makes one last best-effort flush. Send failures are expected during an
// outage and are not fatal: the loop just keeps going.
func (f *Flusher) Run(ctx context.Context) {
	t := time.NewTicker(f.interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			fctx, cancel := context.WithTimeout(context.Background(), time.Second)
			_ = f.Flush(fctx)
			cancel()
			return
		case <-t.C:
		case <-f.kick:
		}
		if err := f.Flush(ctx); err != nil && ctx.Err() == nil {
			slog.Debug("monitor flush deferred", "pending", f.Pending(), "err", err)
		}
	}
}

// ConfigEnvelope wraps a probe.Config as a mon-config envelope.
func ConfigEnvelope(cfg probe.Config) (channel.Envelope, error) {
	return channel.NewEnvelope(channel.TypeMonConfig, "mon-config", cfg)
}

// DecodeConfig reads the probe.Config out of a mon-config envelope (the agent
// calls this from its channel handler and passes the result to Engine.Apply).
func DecodeConfig(env channel.Envelope) (probe.Config, error) {
	var cfg probe.Config
	if env.Type != channel.TypeMonConfig {
		return cfg, fmt.Errorf("monitor: envelope type %q is not %q", env.Type, channel.TypeMonConfig)
	}
	if err := json.Unmarshal(env.Payload, &cfg); err != nil {
		return cfg, fmt.Errorf("monitor: bad mon-config payload: %w", err)
	}
	return cfg, nil
}

// Sample is one stored point: a probe result with the identity the server
// attaches (never trusted from the agent).
type Sample struct {
	// Agent is the monitor agent's verified machine id.
	Agent string
	// HistoryKey is the unique (ip, origin) history this target belongs to;
	// empty if the target maps to no known job.
	HistoryKey string
	Result     probe.Result
}

// Sink is the time-series store behind the ingest path. The real store
// (Prometheus / VictoriaMetrics) implements this later; MemorySink serves
// tests. Write must be safe for concurrent use.
type Sink interface {
	Write(ctx context.Context, samples []Sample) error
}

// MemorySink is a simple in-memory Sink.
type MemorySink struct {
	mu      sync.Mutex
	samples []Sample
}

// Write implements Sink.
func (m *MemorySink) Write(_ context.Context, s []Sample) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.samples = append(m.samples, s...)
	return nil
}

// Samples returns a copy of everything written so far.
func (m *MemorySink) Samples() []Sample {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]Sample(nil), m.samples...)
}

// HistoryResolver maps a target id to its (ip, origin) history key. Jobs
// implements it via HistoryKeyFor.
type HistoryResolver func(targetID string) (key string, ok bool)
