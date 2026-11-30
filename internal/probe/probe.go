// Package probe is the monitor-agent side probe engine (architecture 8.1): one
// pluggable Prober per probe type (HTTP(S), TCP connect, ICMP, DNS), driven by
// a configuration the main server pushes. Frequency and timeouts come from
// that pushed Config; the agent-local constants here are last-resort fallbacks
// that only fill a value the server left out.
//
// The engine never stops on its own: probe failures are results, not errors,
// and results are handed to a callback (internal/monitor buffers them while
// the channel is down).
package probe

import (
	"context"
	"fmt"
	"sync"
	"time"
)

// Type is a probe type, chosen per target.
type Type string

// Probe types.
const (
	TypeHTTP Type = "http"
	TypeTCP  Type = "tcp"
	TypeICMP Type = "icmp"
	TypeDNS  Type = "dns"
)

// Interval bounds and agent-local fallbacks (architecture 8.1, decision table
// rows 16 and 17). The server's pushed values win; these apply only to a value
// the server did not supply.
const (
	// MinInterval is the lowest probe period (300 ms).
	MinInterval = 300 * time.Millisecond
	// MaxInterval caps the probe period ("several seconds", not minutes).
	MaxInterval = 60 * time.Second
	// FallbackInterval is used when no interval was pushed.
	FallbackInterval = time.Second

	FallbackHTTPTimeout = 2 * time.Second
	FallbackTCPTimeout  = 1500 * time.Millisecond
	FallbackICMPTimeout = time.Second
	FallbackDNSTimeout  = 2 * time.Second
)

// FallbackTimeout is the agent-local timeout for a probe type.
func FallbackTimeout(t Type) time.Duration {
	switch t {
	case TypeHTTP:
		return FallbackHTTPTimeout
	case TypeTCP:
		return FallbackTCPTimeout
	case TypeICMP:
		return FallbackICMPTimeout
	case TypeDNS:
		return FallbackDNSTimeout
	}
	return FallbackHTTPTimeout
}

// Target is one thing to probe, as pushed by the server.
type Target struct {
	// ID is unique per agent; results carry it.
	ID   string `json:"id"`
	Type Type   `json:"type"`
	// Address is what to probe: a URL for http, host:port for tcp, a host for
	// icmp, a query name for dns.
	Address string `json:"address"`
	// IP, if set, is the address to connect to for http and tcp while the
	// request still carries the Address's host (Host header, TLS SNI).
	IP string `json:"ip,omitempty"`
	// Server is the resolver (host:port) for dns; empty means the system one.
	Server string `json:"server,omitempty"`
	// Count is the number of echo requests per ICMP probe (default 1).
	Count int `json:"count,omitempty"`
	// IntervalMS and TimeoutMS override the Config values for this target.
	IntervalMS int `json:"interval_ms,omitempty"`
	TimeoutMS  int `json:"timeout_ms,omitempty"`
}

// TLSInfo is what an HTTPS probe learns about the peer's TLS session.
type TLSInfo struct {
	Version  string    `json:"version"`
	Cipher   string    `json:"cipher,omitempty"`
	Subject  string    `json:"subject,omitempty"`
	Issuer   string    `json:"issuer,omitempty"`
	NotAfter time.Time `json:"not_after"`
	DNSNames []string  `json:"dns_names,omitempty"`
	ALPN     string    `json:"alpn,omitempty"`
}

// Result is one probe outcome. Failure is a normal result (OK false, Error
// set), never a Go error.
type Result struct {
	TargetID string        `json:"target_id"`
	Type     Type          `json:"type"`
	Time     time.Time     `json:"time"`
	OK       bool          `json:"ok"`
	Latency  time.Duration `json:"latency_ns"`
	Error    string        `json:"error,omitempty"`

	// HTTP.
	Status int      `json:"status,omitempty"`
	TLS    *TLSInfo `json:"tls,omitempty"`
	// ICMP: Sent and Received echo counts; Loss is the lost fraction 0..1.
	Sent     int     `json:"sent,omitempty"`
	Received int     `json:"received,omitempty"`
	Loss     float64 `json:"loss,omitempty"`
	// DNS: the resolved answers.
	Answer []string `json:"answer,omitempty"`
}

// Prober probes targets of one type. Implementations must be safe for
// concurrent use and must return when ctx is done or timeout elapses.
type Prober interface {
	Type() Type
	Probe(ctx context.Context, t Target, timeout time.Duration) Result
}

// Config is the server-pushed monitor configuration (the TypeMonConfig
// payload). A new Config replaces the previous one wholesale.
type Config struct {
	// IntervalMS is the global default probe period.
	IntervalMS int `json:"interval_ms,omitempty"`
	// TimeoutMS holds the pushed timeout per probe type.
	TimeoutMS map[Type]int `json:"timeout_ms,omitempty"`
	Targets   []Target     `json:"targets"`
}

// Interval is the effective probe period for t, clamped to the allowed range.
func (c Config) Interval(t Target) time.Duration {
	d := time.Duration(t.IntervalMS) * time.Millisecond
	if d <= 0 {
		d = time.Duration(c.IntervalMS) * time.Millisecond
	}
	if d <= 0 {
		d = FallbackInterval
	}
	return min(max(d, MinInterval), MaxInterval)
}

// Timeout is the effective timeout for t: the target override, else the
// pushed per-type value, else the local fallback.
func (c Config) Timeout(t Target) time.Duration {
	if t.TimeoutMS > 0 {
		return time.Duration(t.TimeoutMS) * time.Millisecond
	}
	if ms := c.TimeoutMS[t.Type]; ms > 0 {
		return time.Duration(ms) * time.Millisecond
	}
	return FallbackTimeout(t.Type)
}

// Engine runs one probe loop per configured target and reports every result
// to out. It runs until its context is cancelled and never stops otherwise.
type Engine struct {
	out func(Result)
	now func() time.Time

	mu      sync.Mutex
	probers map[Type]Prober
	cfg     Config
	ctx     context.Context // set by Run; nil before
	loops   map[string]*loop
	wg      sync.WaitGroup
}

// loop owns an ID until its cancelled generation has fully drained. All fields
// except done are protected by Engine.mu; next coalesces reconfiguration.
type loop struct {
	key      string
	cancel   context.CancelFunc
	retiring bool
	next     *loopConfig
	done     chan struct{}
}

type loopConfig struct {
	target            Target
	interval, timeout time.Duration
	key               string
}

// NewEngine returns an engine with the four built-in probers registered. out
// is called from probe goroutines and must be safe for concurrent use.
func NewEngine(out func(Result)) *Engine {
	e := &Engine{
		out:     out,
		now:     time.Now,
		probers: map[Type]Prober{},
		loops:   map[string]*loop{},
	}
	for _, p := range []Prober{NewHTTP(), NewTCP(), NewICMP(), NewDNS()} {
		e.probers[p.Type()] = p
	}
	return e
}

// Register adds or replaces the prober for its type.
func (e *Engine) Register(p Prober) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.probers[p.Type()] = p
}

// Apply installs a pushed Config. Targets that are new or changed (including
// a changed effective interval or timeout) get a fresh loop; removed targets
// stop. Unchanged targets are left alone. Safe before or during Run.
func (e *Engine) Apply(cfg Config) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.cfg = cfg
	e.reconcileLocked()
}

// Config returns the currently applied configuration.
func (e *Engine) Config() Config {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.cfg
}

// Run starts the loops and blocks until ctx is cancelled, then waits for them.
func (e *Engine) Run(ctx context.Context) {
	e.mu.Lock()
	e.ctx = ctx
	e.reconcileLocked()
	e.mu.Unlock()

	<-ctx.Done()

	e.mu.Lock()
	for _, l := range e.loops {
		l.next = nil
		l.retiring = true
		l.cancel()
	}
	e.ctx = nil
	e.mu.Unlock()
	e.wg.Wait()
}

func (e *Engine) reconcileLocked() {
	if e.ctx == nil || e.ctx.Err() != nil {
		return
	}
	want := map[string]*loopConfig{}
	for _, t := range e.cfg.Targets {
		if t.ID == "" {
			continue
		}
		interval, timeout := e.cfg.Interval(t), e.cfg.Timeout(t)
		key := fmt.Sprintf("%s|%s|%s|%s|%d|%s|%s", t.Type, t.Address, t.IP, t.Server, t.Count, interval, timeout)
		want[t.ID] = &loopConfig{target: t, interval: interval, timeout: timeout, key: key}
	}
	for id, l := range e.loops {
		next := want[id]
		delete(want, id)
		if !l.retiring && next != nil && next.key == l.key {
			continue
		}
		l.next = next
		l.retiring = true
		l.cancel()
	}
	for id, cfg := range want {
		ctx, cancel := context.WithCancel(e.ctx)
		l := &loop{key: cfg.key, cancel: cancel, done: make(chan struct{})}
		e.loops[id] = l
		e.wg.Add(1)
		go e.ownLoop(ctx, l, cfg)
	}
}

// One owner per ID serializes retirement/replacement without blocking Apply or
// holding mu during a probe, callback or join. Removed IDs keep retiring ownership.
func (e *Engine) ownLoop(ctx context.Context, l *loop, cfg *loopConfig) {
	defer e.wg.Done()
	defer close(l.done)
	for {
		e.runLoop(ctx, cfg.target, cfg.interval, cfg.timeout)
		e.mu.Lock()
		next := l.next
		if e.ctx == nil || e.ctx.Err() != nil || next == nil {
			delete(e.loops, cfg.target.ID)
			e.mu.Unlock()
			return
		}
		ctx, l.cancel = context.WithCancel(e.ctx)
		l.key, l.retiring, l.next = next.key, false, nil
		cfg = next
		e.mu.Unlock()
	}
}

// outstandingLimit includes running workers, queued completions and callbacks.
// Quotient/remainder avoids overflowing timeout+interval-1 for the ceiling.
func outstandingLimit(interval, timeout time.Duration) int {
	n := timeout / interval
	if timeout%interval != 0 {
		n++
	}
	return int(n) + 2
}

type completion struct {
	sequence uint64
	start    time.Time
	result   Result
}

func (e *Engine) runLoop(ctx context.Context, t Target, interval, timeout time.Duration) {
	tick := time.NewTicker(interval)
	defer tick.Stop()
	n := outstandingLimit(interval, timeout)
	slots := make(chan struct{}, n)
	completed := make(chan completion, n)
	var workers sync.WaitGroup
	emitted := make(chan struct{})
	go func() {
		defer close(emitted)
		pending := make(map[uint64]completion)
		defer func() {
			for range pending {
				<-slots
			}
		}()
		next := uint64(0)
		for c := range completed {
			pending[c.sequence] = c
			for {
				c, ok := pending[next]
				if !ok {
					break
				}
				delete(pending, next)
				if ctx.Err() == nil && e.out != nil {
					c.result.Time = c.start
					e.out(c.result)
				}
				<-slots
				next++
			}
			if ctx.Err() != nil {
				// Workers may drop their completion on cancellation. Drain every delivered
				// envelope; workers release their own slot if they did not deliver it.
				for range completed {
					<-slots
				}
				return
			}
		}
	}()
	var startMu sync.Mutex
	var sequence uint64
	dispatch := func() {
		if ctx.Err() != nil {
			return
		}
		select {
		case slots <- struct{}{}:
		default:
			return // abnormal output/scheduler stall: skip, never queue or catch up
		}
		workers.Add(1)
		go func() {
			defer workers.Done()
			delivered := false
			defer func() {
				if !delivered {
					<-slots
				}
			}()
			if ctx.Err() != nil {
				return
			}
			e.mu.Lock()
			p := e.probers[t.Type]
			e.mu.Unlock()
			// Assign identity at actual worker start, rather than goroutine creation:
			// a descheduled worker must not get an earlier sequence/later timestamp.
			startMu.Lock()
			seq := sequence
			sequence++
			start := e.now()
			startMu.Unlock()
			pctx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			var r Result
			if p == nil {
				r.Error = "no prober for type " + string(t.Type)
			} else {
				r = p.Probe(pctx, t, timeout)
			}
			r.TargetID, r.Type, r.Time = t.ID, t.Type, start
			if ctx.Err() != nil {
				return
			}
			select {
			case completed <- completion{sequence: seq, start: start, result: r}:
				delivered = true
			case <-ctx.Done():
			}
		}()
	}
	dispatch() // preserve the immediate first probe
	for {
		select {
		case <-ctx.Done():
			workers.Wait()
			close(completed)
			<-emitted
			return
		case <-tick.C:
			dispatch()
		}
	}
}
