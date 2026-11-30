package probe

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

func TestHTTPProbe(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/slow":
			time.Sleep(150 * time.Millisecond)
		case "/missing":
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()

	res := NewHTTP().Probe(context.Background(), Target{Type: TypeHTTP, Address: srv.URL + "/"}, time.Second)
	if !res.OK || res.Status != 200 || res.Error != "" {
		t.Fatalf("200 probe = %+v", res)
	}
	if res.TLS != nil {
		t.Errorf("plain http must have no TLS info: %+v", res.TLS)
	}

	slow := NewHTTP().Probe(context.Background(), Target{Type: TypeHTTP, Address: srv.URL + "/slow"}, time.Second)
	if !slow.OK || slow.Latency < 150*time.Millisecond || slow.Latency > time.Second {
		t.Errorf("slow latency = %v (ok=%v), want >= 150ms", slow.Latency, slow.OK)
	}

	nf := NewHTTP().Probe(context.Background(), Target{Type: TypeHTTP, Address: srv.URL + "/missing"}, time.Second)
	if nf.OK || nf.Status != 404 {
		t.Errorf("404 probe = %+v, want not OK with status 404", nf)
	}

	// A hostname that cannot be dialled, steered to the server by Target.IP.
	host, port, _ := net.SplitHostPort(strings.TrimPrefix(srv.URL, "http://"))
	via := NewHTTP().Probe(context.Background(), Target{Type: TypeHTTP, Address: "http://monitored.invalid:" + port + "/", IP: host}, time.Second)
	if !via.OK || via.Status != 200 {
		t.Errorf("probe with IP override = %+v", via)
	}

	// Timeout -> failure result, not a hang.
	start := time.Now()
	to := NewHTTP().Probe(context.Background(), Target{Type: TypeHTTP, Address: srv.URL + "/slow"}, 40*time.Millisecond)
	if to.OK || to.Error == "" || time.Since(start) > time.Second {
		t.Errorf("timeout probe = %+v after %v", to, time.Since(start))
	}

	// Unreachable.
	srv.Close()
	down := NewHTTP().Probe(context.Background(), Target{Type: TypeHTTP, Address: srv.URL}, time.Second)
	if down.OK || down.Error == "" {
		t.Errorf("closed server probe = %+v", down)
	}

	if bad := NewHTTP().Probe(context.Background(), Target{Type: TypeHTTP, Address: "ftp://x"}, time.Second); bad.OK || bad.Error == "" {
		t.Errorf("bad address = %+v", bad)
	}
}

func TestHTTPSProbeTLSInfo(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())

	p := &HTTP{TLSConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}}
	res := p.Probe(context.Background(), Target{Type: TypeHTTP, Address: srv.URL}, 2*time.Second)
	if !res.OK || res.Status != 200 {
		t.Fatalf("https probe = %+v", res)
	}
	if res.TLS == nil || !strings.HasPrefix(res.TLS.Version, "TLS 1.") || res.TLS.NotAfter.Before(time.Now()) || res.TLS.Subject == "" {
		t.Errorf("TLS info = %+v", res.TLS)
	}

	// Untrusted cert (default roots): availability probe still succeeds and captures TLS info.
	untrusted := NewHTTP().Probe(context.Background(), Target{Type: TypeHTTP, Address: srv.URL}, 2*time.Second)
	if !untrusted.OK || untrusted.Status != 200 || untrusted.Error != "" {
		t.Errorf("untrusted certificate probe should succeed: %+v", untrusted)
	}
	if untrusted.TLS == nil || untrusted.TLS.Subject == "" {
		t.Errorf("untrusted certificate probe missing TLS info: %+v", untrusted.TLS)
	}
}

func TestTCPProbe(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()

	res := NewTCP().Probe(context.Background(), Target{Type: TypeTCP, Address: ln.Addr().String()}, time.Second)
	if !res.OK || res.Error != "" || res.Latency <= 0 || res.Latency > time.Second {
		t.Fatalf("tcp probe = %+v", res)
	}

	// IP override keeps the port of Address.
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	via := NewTCP().Probe(context.Background(), Target{Type: TypeTCP, Address: "monitored.invalid:" + port, IP: "127.0.0.1"}, time.Second)
	if !via.OK {
		t.Errorf("tcp probe with IP override = %+v", via)
	}

	addr := ln.Addr().String()
	ln.Close()
	down := NewTCP().Probe(context.Background(), Target{Type: TypeTCP, Address: addr}, time.Second)
	if down.OK || down.Error == "" {
		t.Errorf("closed port probe = %+v, want failure", down)
	}
}

func TestICMPProbeLoopback(t *testing.T) {
	if err := ICMPAvailable(); err != nil {
		t.Skipf("SKIPPED (live ICMP needs an ICMP socket: root/CAP_NET_RAW or net.ipv4.ping_group_range): %v", err)
	}
	res := NewICMP().Probe(context.Background(), Target{Type: TypeICMP, Address: "127.0.0.1", Count: 3}, 2*time.Second)
	if !res.OK || res.Sent != 3 || res.Received != 3 || res.Loss != 0 {
		t.Fatalf("icmp loopback = %+v", res)
	}
	if res.Latency <= 0 || res.Latency > time.Second {
		t.Errorf("icmp RTT = %v", res.Latency)
	}
}

func TestICMPProbeFailsWithoutSocketOrReply(t *testing.T) {
	// A target that cannot be resolved is a failure result in any environment.
	res := NewICMP().Probe(context.Background(), Target{Type: TypeICMP, Address: "no-such-host.invalid"}, 300*time.Millisecond)
	if res.OK || res.Error == "" {
		t.Errorf("unresolvable icmp target = %+v", res)
	}
}

// dnsTestServer answers A queries for the names in zone over UDP and counts
// the queries it received.
type dnsTestServer struct {
	pc      net.PacketConn
	mu      sync.Mutex
	queries int
}

func newDNSTestServer(t *testing.T, zone map[string]netip.Addr, delay time.Duration) *dnsTestServer {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &dnsTestServer{pc: pc}
	t.Cleanup(func() { pc.Close() })
	go func() {
		buf := make([]byte, 512)
		for {
			n, from, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			var p dnsmessage.Parser
			h, err := p.Start(buf[:n])
			if err != nil {
				continue
			}
			q, err := p.Question()
			if err != nil {
				continue
			}
			s.mu.Lock()
			s.queries++
			s.mu.Unlock()
			time.Sleep(delay)
			resp := dnsmessage.Message{
				Header:    dnsmessage.Header{ID: h.ID, Response: true, Authoritative: true, RecursionAvailable: true},
				Questions: []dnsmessage.Question{q},
			}
			name := strings.TrimSuffix(q.Name.String(), ".")
			if ip, ok := zone[name]; ok && q.Type == dnsmessage.TypeA {
				resp.Answers = []dnsmessage.Resource{{
					Header: dnsmessage.ResourceHeader{Name: q.Name, Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET, TTL: 60},
					Body:   &dnsmessage.AResource{A: ip.As4()},
				}}
			} else if !ok {
				resp.Header.RCode = dnsmessage.RCodeNameError
			}
			out, err := resp.Pack()
			if err != nil {
				continue
			}
			_, _ = pc.WriteTo(out, from)
		}
	}()
	return s
}

func TestDNSProbe(t *testing.T) {
	srv := newDNSTestServer(t, map[string]netip.Addr{"svc.test": netip.MustParseAddr("10.1.2.3")}, 80*time.Millisecond)
	server := srv.pc.LocalAddr().String()

	res := NewDNS().Probe(context.Background(), Target{Type: TypeDNS, Address: "svc.test", Server: server}, 2*time.Second)
	if !res.OK || !slices.Equal(res.Answer, []string{"10.1.2.3"}) {
		t.Fatalf("dns probe = %+v", res)
	}
	if res.Latency < 80*time.Millisecond || res.Latency > 2*time.Second {
		t.Errorf("dns latency = %v, want >= 80ms (server delay)", res.Latency)
	}

	nx := NewDNS().Probe(context.Background(), Target{Type: TypeDNS, Address: "missing.test", Server: server}, 2*time.Second)
	if nx.OK || nx.Error == "" {
		t.Errorf("NXDOMAIN probe = %+v, want failure", nx)
	}

	to := NewDNS().Probe(context.Background(), Target{Type: TypeDNS, Address: "svc.test", Server: server}, 20*time.Millisecond)
	if to.OK {
		t.Errorf("dns probe with a 20ms timeout against an 80ms server = %+v, want failure", to)
	}
}

// collector gathers engine results.
type collector struct {
	mu  sync.Mutex
	res []Result
}

func (c *collector) add(r Result) {
	c.mu.Lock()
	c.res = append(c.res, r)
	c.mu.Unlock()
}

func (c *collector) forTarget(id string) []Result {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []Result
	for _, r := range c.res {
		if r.TargetID == id {
			out = append(out, r)
		}
	}
	return out
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func startEngine(t *testing.T, out func(Result)) *Engine {
	t.Helper()
	e := NewEngine(out)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { e.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	return e
}

func TestConfigResolution(t *testing.T) {
	cfg := Config{IntervalMS: 500, TimeoutMS: map[Type]int{TypeHTTP: 700}}
	if got := cfg.Interval(Target{}); got != 500*time.Millisecond {
		t.Errorf("global interval = %v", got)
	}
	if got := cfg.Interval(Target{IntervalMS: 1200}); got != 1200*time.Millisecond {
		t.Errorf("override interval = %v", got)
	}
	if got := cfg.Interval(Target{IntervalMS: 50}); got != MinInterval {
		t.Errorf("clamped low interval = %v, want %v", got, MinInterval)
	}
	if got := (Config{}).Interval(Target{}); got != FallbackInterval {
		t.Errorf("fallback interval = %v", got)
	}
	if got := cfg.Timeout(Target{Type: TypeHTTP}); got != 700*time.Millisecond {
		t.Errorf("pushed timeout = %v", got)
	}
	if got := cfg.Timeout(Target{Type: TypeHTTP, TimeoutMS: 90}); got != 90*time.Millisecond {
		t.Errorf("override timeout = %v", got)
	}
	if got := cfg.Timeout(Target{Type: TypeTCP}); got != FallbackTCPTimeout {
		t.Errorf("fallback timeout = %v", got)
	}
}

func TestEngineFrequencyComesFromPushedConfig(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()

	var col collector
	e := startEngine(t, col.add)
	tgt := Target{ID: "t1", Type: TypeTCP, Address: ln.Addr().String()}

	// Fast config: 300 ms (the minimum) -> several results in ~1.3 s.
	e.Apply(Config{IntervalMS: 300, Targets: []Target{tgt}})
	waitFor(t, "4 results at 300ms", func() bool { return len(col.forTarget("t1")) >= 4 })
	rs := col.forTarget("t1")
	for i := 1; i < len(rs); i++ {
		if gap := rs[i].Time.Sub(rs[i-1].Time); gap < 250*time.Millisecond || gap > 600*time.Millisecond {
			t.Errorf("gap %d = %v, want about 300ms", i, gap)
		}
	}
	for _, r := range rs {
		if !r.OK || r.Type != TypeTCP || r.TargetID != "t1" {
			t.Errorf("result %+v", r)
		}
	}

	// A pushed slower per-target override takes effect: far fewer results.
	e.Apply(Config{IntervalMS: 300, Targets: []Target{{ID: "t1", Type: TypeTCP, Address: tgt.Address, IntervalMS: 5000}}})
	time.Sleep(100 * time.Millisecond) // let the old loop drain
	n := len(col.forTarget("t1"))
	time.Sleep(900 * time.Millisecond)
	if got := len(col.forTarget("t1")) - n; got > 2 {
		t.Errorf("after pushing a 5s interval, %d results in 0.9s; want at most 2 (restart probe + none)", got)
	}

	// Removing the target stops its loop.
	e.Apply(Config{})
	time.Sleep(100 * time.Millisecond)
	n = len(col.forTarget("t1"))
	time.Sleep(400 * time.Millisecond)
	if got := len(col.forTarget("t1")); got != n {
		t.Errorf("target removed but results kept coming (%d -> %d)", n, got)
	}
}

func TestEngineTimeoutComesFromPushedConfig(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(400 * time.Millisecond)
	}))
	defer srv.Close()

	var col collector
	e := startEngine(t, col.add)
	tgt := Target{ID: "h", Type: TypeHTTP, Address: srv.URL}

	// Pushed 100 ms timeout (server sleeps 400 ms): failure. The local HTTP
	// fallback (2 s) would have succeeded, so this proves the pushed value wins.
	e.Apply(Config{IntervalMS: 5000, TimeoutMS: map[Type]int{TypeHTTP: 100}, Targets: []Target{tgt}})
	waitFor(t, "first result", func() bool { return len(col.forTarget("h")) >= 1 })
	if r := col.forTarget("h")[0]; r.OK {
		t.Errorf("with pushed 100ms timeout the probe should fail: %+v", r)
	}

	// Push 3 s: succeeds.
	e.Apply(Config{IntervalMS: 5000, TimeoutMS: map[Type]int{TypeHTTP: 3000}, Targets: []Target{tgt}})
	waitFor(t, "result after timeout change", func() bool {
		rs := col.forTarget("h")
		return len(rs) >= 2 && rs[len(rs)-1].OK
	})
}

func TestEngineNeverStopsOnFailingTargets(t *testing.T) {
	var col collector
	e := startEngine(t, col.add)
	// Closed port, unknown type, unresolvable name: all just failing results.
	e.Apply(Config{IntervalMS: 300, TimeoutMS: map[Type]int{TypeTCP: 200}, Targets: []Target{
		{ID: "down", Type: TypeTCP, Address: "127.0.0.1:1"},
		{ID: "weird", Type: "gopher", Address: "x"},
	}})
	waitFor(t, "repeated failures", func() bool {
		return len(col.forTarget("down")) >= 3 && len(col.forTarget("weird")) >= 2
	})
	for _, r := range col.forTarget("down") {
		if r.OK {
			t.Errorf("closed port result OK: %+v", r)
		}
	}
}

// functionProber keeps lifecycle tests independent of real network timing.
type functionProber struct {
	kind  Type
	probe func(context.Context, Target, time.Duration) Result
}

func (p functionProber) Type() Type { return p.kind }
func (p functionProber) Probe(ctx context.Context, t Target, timeout time.Duration) Result {
	return p.probe(ctx, t, timeout)
}

func TestEngineParallelCadenceAndStartTime(t *testing.T) {
	for _, fullTimeout := range []bool{false, true} {
		t.Run(fmt.Sprint("fullTimeout=", fullTimeout), func(t *testing.T) {
			var mu sync.Mutex
			starts := map[Type][]time.Time{}
			active, peak := 0, 0
			var col collector
			e := startEngine(t, col.add)
			for _, kind := range []Type{TypeHTTP, TypeTCP, TypeDNS} {
				e.Register(functionProber{kind, func(ctx context.Context, target Target, timeout time.Duration) Result {
					start := time.Now()
					mu.Lock()
					starts[target.Type] = append(starts[target.Type], start)
					if target.Type == TypeHTTP {
						active++
						peak = max(peak, active)
					}
					mu.Unlock()
					if target.Type == TypeHTTP {
						defer func() { mu.Lock(); active--; mu.Unlock() }()
						delay := timeout - 30*time.Millisecond
						if fullTimeout {
							delay = timeout + time.Second
						}
						timer := time.NewTimer(delay)
						defer timer.Stop()
						select {
						case <-ctx.Done():
							return Result{Error: ctx.Err().Error(), Time: time.Now().Add(time.Hour)}
						case <-timer.C:
						}
					}
					return Result{OK: true, Time: time.Now().Add(time.Hour), Latency: time.Since(start)}
				}})
			}
			e.Apply(Config{IntervalMS: 300, Targets: []Target{
				{ID: "slow", Type: TypeHTTP, TimeoutMS: 850}, {ID: "tcp", Type: TypeTCP}, {ID: "dns", Type: TypeDNS},
			}})
			waitFor(t, "overlapping results", func() bool { return len(col.forTarget("slow")) >= 4 })
			mu.Lock()
			defer mu.Unlock()
			if peak < 3 {
				t.Errorf("peak HTTP concurrency = %d, want >=3", peak)
			}
			for _, kind := range []Type{TypeHTTP, TypeTCP, TypeDNS} {
				times := starts[kind]
				if len(times) < 6 {
					t.Errorf("%s only started %d probes", kind, len(times))
					continue
				}
				for i := 1; i < 6; i++ {
					if gap := times[i].Sub(times[i-1]); gap < 180*time.Millisecond || gap > 450*time.Millisecond {
						t.Errorf("%s cadence gap = %v", kind, gap)
					}
				}
			}
			for i, r := range col.forTarget("slow") {
				if delta := r.Time.Sub(starts[TypeHTTP][i]); delta > 0 || delta < -100*time.Millisecond {
					t.Errorf("result %d Time = %v, actual entry = %v", i, r.Time, starts[TypeHTTP][i])
				}
				if r.OK == fullTimeout {
					t.Errorf("result OK=%v with fullTimeout=%v", r.OK, fullTimeout)
				}
			}
		})
	}
}

func TestEngineOrderedEmitterDoesNotBlockDispatch(t *testing.T) {
	var mu sync.Mutex
	count := 0
	first := make(chan struct{})
	var col collector
	e := startEngine(t, col.add)
	e.Register(functionProber{TypeHTTP, func(ctx context.Context, _ Target, _ time.Duration) Result {
		mu.Lock()
		count++
		n := count
		mu.Unlock()
		if n == 1 {
			select {
			case <-first:
			case <-ctx.Done():
			}
		}
		return Result{OK: true, Status: n, Time: time.Now().Add(time.Hour)}
	}})
	e.Apply(Config{IntervalMS: 300, Targets: []Target{{ID: "h", Type: TypeHTTP, TimeoutMS: 2000}}})
	waitFor(t, "three launches before first completion", func() bool { mu.Lock(); defer mu.Unlock(); return count >= 3 })
	if rs := col.forTarget("h"); len(rs) != 0 {
		t.Fatalf("out-of-order emission: %+v", rs)
	}
	close(first)
	waitFor(t, "ordered completions", func() bool { return len(col.forTarget("h")) >= 3 })
	rs := col.forTarget("h")
	for i, r := range rs {
		if r.Status != i+1 {
			t.Errorf("result %d has launch %d", i, r.Status)
		}
		if r.Time.After(time.Now()) {
			t.Errorf("prober completion timestamp was retained: %v", r.Time)
		}
		if i > 0 && r.Time.Before(rs[i-1].Time) {
			t.Error("start times out of order")
		}
	}
}

func TestEngineOutstandingBoundAndRetirement(t *testing.T) {
	for _, tc := range []struct {
		timeout, interval time.Duration
		want              int
	}{
		{2 * time.Second, time.Second, 4}, {850 * time.Millisecond, 300 * time.Millisecond, 5},
		{60 * time.Second, MinInterval, 202}, {time.Duration(1<<63 - 1), time.Duration(1 << 62), 4},
	} {
		if got := outstandingLimit(tc.interval, tc.timeout); got != tc.want {
			t.Errorf("limit = %d, want %d", got, tc.want)
		}
	}
	blocked, release := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	var once sync.Once
	var mu sync.Mutex
	starts := []string{}
	var col collector
	e := startEngine(t, func(r Result) {
		if r.TargetID == "h" && r.Error == "old" {
			once.Do(func() { close(blocked); <-release })
		}
		col.add(r)
	})
	t.Cleanup(func() { releaseOnce.Do(func() { close(release) }) })
	e.Register(functionProber{TypeHTTP, func(ctx context.Context, target Target, _ time.Duration) Result {
		mu.Lock()
		starts = append(starts, target.Address)
		mu.Unlock()
		return Result{OK: true, Error: target.Address}
	}})
	cfg := func(address string) Config {
		return Config{IntervalMS: 300, Targets: []Target{{ID: "h", Type: TypeHTTP, Address: address, TimeoutMS: 100}}}
	}
	e.Apply(cfg("old"))
	select {
	case <-blocked:
	case <-time.After(time.Second):
		t.Fatal("output did not start")
	}
	e.mu.Lock()
	owner := e.loops["h"]
	e.mu.Unlock()
	// N=3 includes the callback. A permanently stalled output admits no more.
	time.Sleep(1100 * time.Millisecond)
	mu.Lock()
	n := len(starts)
	mu.Unlock()
	if n != 3 {
		t.Errorf("admitted %d samples with stalled output, want 3", n)
	}
	e.Apply(cfg("changed"))
	e.Apply(Config{})
	e.Apply(cfg("replacement"))
	e.mu.Lock()
	if e.loops["h"] != owner || owner.next.target.Address != "replacement" {
		t.Error("retiring ownership or coalesced replacement lost")
	}
	e.mu.Unlock()
	mu.Lock()
	n = len(starts)
	mu.Unlock()
	if n != 3 {
		t.Error("replacement launched before callback drained")
	}
	releaseOnce.Do(func() { close(release) })
	waitFor(t, "replacement after drain", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(starts) > 3
	})
	mu.Lock()
	if starts[3] != "replacement" {
		t.Errorf("intermediate replacement started: %v", starts)
	}
	mu.Unlock()
	waitFor(t, "replacement output", func() bool { return len(col.forTarget("h")) >= 2 })
	for _, r := range col.forTarget("h")[1:] {
		if r.Error != "replacement" {
			t.Errorf("obsolete queued result emitted: %+v", r)
		}
	}
	e.Apply(Config{})
	select {
	case <-owner.done:
	case <-time.After(time.Second):
		t.Fatal("owner did not drain")
	}
}

func TestEngineReconfigureAndShutdownDrainWorkers(t *testing.T) {
	var mu sync.Mutex
	active := map[string]int{}
	starts := map[string]int{}
	var col collector
	e := startEngine(t, col.add)
	e.Register(functionProber{TypeHTTP, func(ctx context.Context, target Target, _ time.Duration) Result {
		mu.Lock()
		active[target.ID]++
		starts[target.ID]++
		mu.Unlock()
		defer func() { mu.Lock(); active[target.ID]--; mu.Unlock() }()
		<-ctx.Done()
		return Result{Error: ctx.Err().Error()}
	}})
	stable := Target{ID: "stable", Type: TypeHTTP, TimeoutMS: 100}
	var owners []*loop
	for i := 0; i < 12; i++ {
		target := Target{ID: "changing", Type: TypeHTTP, Address: fmt.Sprint(i), TimeoutMS: 1000 + i, IntervalMS: 300 + i}
		e.Apply(Config{IntervalMS: 300, Targets: []Target{target, stable}})
		waitFor(t, "changed generation start", func() bool { mu.Lock(); defer mu.Unlock(); return starts["changing"] >= i+1 })
		e.mu.Lock()
		owners = append(owners, e.loops["changing"])
		stableOwner := e.loops["stable"]
		e.mu.Unlock()
		e.Apply(Config{IntervalMS: 300, Targets: []Target{stable}})
		e.mu.Lock()
		if e.loops["stable"] != stableOwner {
			t.Error("unchanged target restarted")
		}
		e.mu.Unlock()
	}
	e.Apply(Config{})
	for _, owner := range owners {
		select {
		case <-owner.done:
		case <-time.After(time.Second):
			t.Fatal("generation owner leaked")
		}
	}
	waitFor(t, "workers drained", func() bool { mu.Lock(); defer mu.Unlock(); return active["changing"] == 0 && active["stable"] == 0 })
	if len(col.forTarget("changing")) != 0 {
		t.Error("cancelled generations published measurements")
	}
}

func TestEngineShutdownJoinsInflightAndPendingReplacement(t *testing.T) {
	var col collector
	e := NewEngine(col.add)
	entered, cancelled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var enteredOnce, cancelledOnce, releaseOnce sync.Once
	e.Register(functionProber{TypeHTTP, func(ctx context.Context, _ Target, _ time.Duration) Result {
		enteredOnce.Do(func() { close(entered) })
		<-ctx.Done()
		cancelledOnce.Do(func() { close(cancelled) })
		<-release // simulate cancellation cleanup before the prober returns
		return Result{OK: true}
	}})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { e.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); releaseOnce.Do(func() { close(release) }); <-done })
	e.Apply(Config{IntervalMS: 300, Targets: []Target{{ID: "h", Type: TypeHTTP, TimeoutMS: 5000}}})
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("worker did not start")
	}
	e.mu.Lock()
	owner := e.loops["h"]
	e.mu.Unlock()
	e.Apply(Config{})
	e.Apply(Config{Targets: []Target{{ID: "h", Type: TypeHTTP, Address: "replacement"}}})
	cancel()
	select {
	case <-cancelled:
	case <-time.After(time.Second):
		t.Fatal("generation not cancelled")
	}
	select {
	case <-done:
		t.Fatal("Run returned before worker drained")
	default:
	}
	releaseOnce.Do(func() { close(release) })
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Run leaked workers/emitter")
	}
	select {
	case <-owner.done:
	default:
		t.Error("owner was not joined")
	}
	e.mu.Lock()
	remaining := len(e.loops)
	e.mu.Unlock()
	if remaining != 0 || len(col.forTarget("h")) != 0 {
		t.Error("shutdown retained ownership or published obsolete work")
	}
}

func TestEngineUnknownProberUsesStartTime(t *testing.T) {
	var col collector
	e := NewEngine(col.add)
	start := time.Unix(123, 456)
	e.now = func() time.Time { return start }
	e.Apply(Config{Targets: []Target{{ID: "unknown", Type: "unknown"}}})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { e.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	waitFor(t, "unknown prober result", func() bool { return len(col.forTarget("unknown")) > 0 })
	r := col.forTarget("unknown")[0]
	if r.Time != start || r.OK || r.Type != "unknown" || r.Error == "" {
		t.Fatalf("unknown result = %+v", r)
	}
}
