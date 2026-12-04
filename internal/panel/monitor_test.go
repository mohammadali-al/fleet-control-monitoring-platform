package panel

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/capture"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/channel"
	exe "github.com/mohammadali-al/fleet-control-monitoring-platform/internal/exec"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/fleet"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/monitor"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/probe"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/registry"
	"golang.org/x/net/dns/dnsmessage"
)

func startPanelFakeDNS(t *testing.T, records map[string]net.IP) string {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pc.Close() })
	go func() {
		buf := make([]byte, 512)
		for {
			n, from, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			var msg dnsmessage.Message
			if err := msg.Unpack(buf[:n]); err != nil || len(msg.Questions) == 0 {
				continue
			}
			q := msg.Questions[0]
			name := strings.TrimSuffix(q.Name.String(), ".")
			resp := dnsmessage.Message{
				Header: dnsmessage.Header{
					ID:                 msg.Header.ID,
					Response:           true,
					RecursionDesired:   msg.Header.RecursionDesired,
					RecursionAvailable: true,
				},
				Questions: []dnsmessage.Question{q},
			}
			if ip, ok := records[name]; ok && q.Type == dnsmessage.TypeA {
				resp.Answers = []dnsmessage.Resource{{
					Header: dnsmessage.ResourceHeader{Name: q.Name, Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET, TTL: 60},
					Body:   &dnsmessage.AResource{A: [4]byte(ip.To4())},
				}}
			} else if !ok {
				resp.Header.RCode = dnsmessage.RCodeNameError
			}
			if out, err := resp.Pack(); err == nil {
				_, _ = pc.WriteTo(out, from)
			}
		}
	}()
	return pc.LocalAddr().String()
}

func TestMonitorCreateJobDNSAndProbeTypes(t *testing.T) {
	e := newObsEnv(t, nil)
	e.waitState("mon1", fleet.StateOnline)

	dnsAddr := startPanelFakeDNS(t, map[string]net.IP{
		"dns.example.test": net.ParseIP("198.51.100.12"),
	})

	// Validation errors for probe_types / missing dns name.
	for _, bad := range []map[string]any{
		{"ip": "198.51.100.12", "agent": "mon1", "probe_types": []string{"bogus"}},
		{"ip": "198.51.100.12", "agent": "mon1", "probe_types": []string{"dns"}},
		{"ip": "198.51.100.12", "agent": "mon1", "probe_types": []string{"tcp"}},
	} {
		if code, _ := e.req("POST", "/api/monitor/jobs", bad, nil); code != http.StatusBadRequest {
			t.Errorf("POST /api/monitor/jobs %v = %d, want 400", bad, code)
		}
	}

	// Create a DNS target from Origin + probe_types: ["dns"] + dns_server.
	var created struct{ Job monitor.Job }
	code, _ := e.req("POST", "/api/monitor/jobs", map[string]any{
		"url":         "https://dns.example.test/health",
		"ip":          "198.51.100.12",
		"agent":       "mon1",
		"probe_types": []string{"dns"},
		"dns_server":  dnsAddr,
	}, &created)
	if code != http.StatusCreated {
		t.Fatalf("create dns job = %d", code)
	}
	job := created.Job
	if len(job.Targets) != 1 || job.Targets[0].Target.Type != probe.TypeDNS {
		t.Fatalf("dns job targets = %+v, want 1 dns target", job.Targets)
	}
	tgt := job.Targets[0].Target
	if tgt.Address != "dns.example.test" || tgt.Server != dnsAddr {
		t.Errorf("dns target = %+v, want address=dns.example.test server=%s", tgt, dnsAddr)
	}

	// Config pushed to mon1 carries the DNS target, and probe.NewDNS() probes it successfully.
	eventually(t, "mon-config with dns target", func() bool {
		return len(e.link("mon1").sentOfType(channel.TypeMonConfig)) > 0
	})
	cfgs := e.link("mon1").sentOfType(channel.TypeMonConfig)
	var pushed probe.Config
	if err := json.Unmarshal(cfgs[len(cfgs)-1].Payload, &pushed); err != nil || len(pushed.Targets) != 1 {
		t.Fatalf("pushed config = %+v %v", pushed, err)
	}
	res := probe.NewDNS().Probe(context.Background(), pushed.Targets[0], 2*time.Second)
	if !res.OK || len(res.Answer) != 1 || res.Answer[0] != "198.51.100.12" {
		t.Fatalf("dns probe result = %+v", res)
	}
	res.TargetID = pushed.Targets[0].ID
	e.link("mon1").h(context.Background(), monDataEnvelope(t, 1, res))

	var live struct {
		Series []fleet.SeriesData `json:"series"`
	}
	if code, _ := e.req("GET", "/api/monitor/live?window=60", nil, &live); code != http.StatusOK || len(live.Series) != 1 || live.Series[0].Type != probe.TypeDNS {
		t.Errorf("live dns series = %d %+v", code, live.Series)
	}

	// Free mon1 so we can test DNS-only job via singular probe_type + dns_name (no URL).
	if code, _ := e.req("POST", "/api/monitor/jobs/"+job.ID+"/delete", map[string]string{}, nil); code != http.StatusOK {
		t.Fatalf("delete job = %d", code)
	}
	var createdNoURL struct{ Job monitor.Job }
	if code, _ := e.req("POST", "/api/monitor/jobs", map[string]any{
		"ip":         "198.51.100.13",
		"agent":      "mon1",
		"probe_type": "dns",
		"dns_name":   "svc.example.test",
	}, &createdNoURL); code != http.StatusCreated {
		t.Fatalf("create dns-only job = %d", code)
	}
	if len(createdNoURL.Job.Targets) != 1 || createdNoURL.Job.Targets[0].Target.Type != probe.TypeDNS || createdNoURL.Job.Targets[0].Target.Address != "svc.example.test" {
		t.Errorf("dns-only job targets = %+v", createdNoURL.Job.Targets)
	}
}

func TestMonitorCreateJobMultiAgentAndSingleJobLock(t *testing.T) {
	e := newObsEnv(t, func(e *obsEnv, _ *fleet.Observe) {
		if err := e.reg.Add(registry.Machine{ID: "mon2", Role: registry.RoleMonitor, PrivateIPs: []string{"10.0.0.4"}, Provisioned: true}); err != nil {
			t.Fatal(err)
		}
	})
	e.waitState("mon1", fleet.StateOnline)
	e.waitState("mon2", fleet.StateOnline)

	// Missing, unknown, non-monitor, and offline agents all fail with 400
	// (one bad agent in the list refuses the whole request).
	if err := e.reg.Add(registry.Machine{
		ID: "mon-off", Role: registry.RoleMonitor, PrivateIPs: []string{"10.0.0.99"}, Provisioned: true,
	}); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []map[string]any{
		{"ip": "198.51.100.10"},
		{"ip": "198.51.100.10", "agent": ""},
		{"ip": "198.51.100.10", "agents": []string{}},
		{"ip": "198.51.100.10", "agents": []string{"does-not-exist"}},
		{"ip": "198.51.100.10", "agents": []string{"mon1", "w1"}},
		{"ip": "198.51.100.10", "agents": []string{"mon1", "mon-off"}},
	} {
		var errResp map[string]string
		if code, _ := e.req("POST", "/api/monitor/jobs", bad, &errResp); code != http.StatusBadRequest || errResp["error"] == "" {
			t.Errorf("POST /api/monitor/jobs %v = %d (%v), want 400 with error", bad, code, errResp)
		}
	}
	var none struct {
		Jobs []monitor.Job `json:"jobs"`
	}
	if e.req("GET", "/api/monitor/config", nil, &none); len(none.Jobs) != 0 {
		t.Fatalf("a refused create left jobs behind: %+v", none.Jobs)
	}

	type cfgAgent struct {
		ID      string `json:"id"`
		Targets int    `json:"targets"`
		JobID   string `json:"job_id"`
		Busy    bool   `json:"busy"`
	}
	type cfgResp struct {
		Agents      []cfgAgent `json:"agents"`
		ActiveJobID string     `json:"active_job_id"`
	}
	var cfg cfgResp
	if code, _ := e.req("GET", "/api/monitor/config", nil, &cfg); code != http.StatusOK || cfg.ActiveJobID != "" {
		t.Fatalf("initial config = %d %+v", code, cfg)
	}

	// One target, several agents: each agent gets the same target set.
	var created struct{ Job monitor.Job }
	if code, _ := e.req("POST", "/api/monitor/jobs", map[string]any{
		"url":    "https://ok.example.test",
		"ip":     "198.51.100.51",
		"agents": []string{"mon1", "mon2"},
	}, &created); code != http.StatusCreated {
		t.Fatalf("create multi-agent job = %d", code)
	}
	if len(created.Job.Agents) != 2 || len(created.Job.Targets) != 6 {
		t.Fatalf("job agents=%v targets=%d, want 2 agents x 3 targets", created.Job.Agents, len(created.Job.Targets))
	}
	for _, id := range []string{"mon1", "mon2"} {
		eventually(t, id+" config pushed", func() bool {
			e.mu.Lock()
			l := e.links[id]
			e.mu.Unlock()
			return l != nil && len(l.sentOfType(channel.TypeMonConfig)) > 0
		})
	}

	cfg = cfgResp{}
	if code, _ := e.req("GET", "/api/monitor/config", nil, &cfg); code != http.StatusOK || cfg.ActiveJobID != created.Job.ID {
		t.Fatalf("config after create = %d %+v", code, cfg)
	}
	for _, a := range cfg.Agents {
		if a.ID == "mon-off" {
			continue
		}
		if !a.Busy || a.JobID != created.Job.ID || a.Targets != 3 {
			t.Errorf("config agent = %+v, want assigned to %s with 3 targets", a, created.Job.ID)
		}
	}

	// A second create (any target, any agent, legacy single agent form too) is refused 409 with active_job.
	for _, body := range []map[string]any{
		{"ip": "198.51.100.52", "agents": []string{"mon1"}},
		{"ip": "198.51.100.52", "agent": "mon2"},
		{"ip": "198.51.100.51", "url": "https://ok.example.test", "agents": []string{"mon1", "mon2"}},
	} {
		var refused struct {
			Error     string `json:"error"`
			ActiveJob struct {
				ID     string   `json:"id"`
				Agents []string `json:"agents"`
			} `json:"active_job"`
		}
		if code, _ := e.req("POST", "/api/monitor/jobs", body, &refused); code != http.StatusConflict ||
			refused.ActiveJob.ID != created.Job.ID || len(refused.ActiveJob.Agents) != 2 || !strings.Contains(refused.Error, "already active") {
			t.Errorf("second create %v = %d %+v, want 409 with active_job %s", body, code, refused, created.Job.ID)
		}
	}

	// Live exposes the active job; the frequency override reaches every agent's copy.
	var live struct {
		Job *struct {
			ID         string   `json:"id"`
			Agents     []string `json:"agents"`
			ProbeTypes []string `json:"probe_types"`
		} `json:"job"`
	}
	if code, _ := e.req("GET", "/api/monitor/live?window=60", nil, &live); code != http.StatusOK || live.Job == nil || live.Job.ID != created.Job.ID || len(live.Job.Agents) != 2 || len(live.Job.ProbeTypes) != 3 {
		t.Errorf("live job = %d %+v", code, live.Job)
	}
	if code, _ := e.req("POST", "/api/monitor/jobs/"+created.Job.ID+"/interval", map[string]any{"target": created.Job.ID + "/icmp", "interval_ms": 2000}, nil); code != http.StatusOK {
		t.Fatalf("interval = %d", code)
	}
	got, _ := e.obs.Jobs.Get(created.Job.ID)
	n := 0
	for _, at := range got.Targets {
		if at.Target.ID == created.Job.ID+"/icmp" && at.Target.IntervalMS == 2000 {
			n++
		}
	}
	if n != 2 {
		t.Errorf("icmp interval override on %d agent copies, want 2", n)
	}

	// Deleting the job releases the lock; a new job can then be created.
	if code, _ := e.req("POST", "/api/monitor/jobs/"+created.Job.ID+"/delete", map[string]string{}, nil); code != http.StatusOK {
		t.Fatalf("delete = %d", code)
	}
	cfg = cfgResp{}
	if code, _ := e.req("GET", "/api/monitor/config", nil, &cfg); code != http.StatusOK || cfg.ActiveJobID != "" {
		t.Errorf("config after delete = %d %+v", code, cfg)
	}
	var again struct{ Job monitor.Job }
	if code, _ := e.req("POST", "/api/monitor/jobs", map[string]any{"ip": "198.51.100.52", "agent": "mon1"}, &again); code != http.StatusCreated || len(again.Job.Agents) != 1 {
		t.Errorf("create after delete = %d %+v", code, again.Job)
	}
}

func TestMonitorOverlaySharedSegmentAndIntervalCounts(t *testing.T) {
	e := newEnv(t)
	o, err := fleet.OpenObserve(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	e.m.SetObserve(o)

	var subA, subB submitResponse
	if st := e.call(t, "POST", "/api/commands", map[string]any{"machines": []string{"w1"}, "command": "echo cmd-alpha"}, &subA); st != http.StatusAccepted {
		t.Fatalf("submit alpha = %d", st)
	}
	if st := e.call(t, "POST", "/api/commands", map[string]any{"machines": []string{"w1"}, "command": "echo cmd-beta"}, &subB); st != http.StatusAccepted {
		t.Fatalf("submit beta = %d", st)
	}
	sessA := subA.Results[0].Session
	sessB := subB.Results[0].Session

	type liveResp struct {
		Now       time.Time     `json:"now"`
		WindowSec int           `json:"window_sec"`
		Commands  []monCommand  `json:"commands"`
		Intervals []monInterval `json:"intervals"`
	}
	var live liveResp
	eventually(t, "both commands on overlay", func() bool {
		live = liveResp{}
		e.call(t, "GET", "/api/monitor/live?window=60", nil, &live)
		return len(live.Commands) == 2 && live.Commands[0].End != nil && live.Commands[1].End != nil
	})
	for _, c := range live.Commands {
		if c.Packets != nil || c.IntervalPackets != nil {
			t.Errorf("before pull command = %+v, want nil packets and interval_packets", c)
		}
	}

	// Build a shared segment mixing sessA (3 records: 2 in -18s bin, 1 in -2s bin)
	// and sessB (2 records in -2s bin), plus a dedicated segment for sessA (1 record in -18s bin).
	now := time.Now().UTC().Truncate(time.Millisecond)
	tOlder := now.Add(-18 * time.Second)
	tRecent := now.Add(-2 * time.Second)

	commitRecs := func(file string, recs []capture.Record) {
		t.Helper()
		var data []byte
		for _, r := range recs {
			b, err := json.Marshal(r)
			if err != nil {
				t.Fatal(err)
			}
			data = append(append(data, b...), '\n')
		}
		part := filepath.Join(t.TempDir(), file+".part")
		if err := os.WriteFile(part, data, 0o640); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(data)
		entry := capture.SegmentEntry{
			File: file, SHA256: hex.EncodeToString(sum[:]), Bytes: int64(len(data)),
			Records: len(recs), StartTime: recs[0].Timestamp, EndTime: recs[len(recs)-1].Timestamp,
			SchemaVersion: capture.SchemaVersion, Compression: capture.CompressionNone,
		}
		if _, err := o.Archive.Commit("w1", entry, part); err != nil {
			t.Fatal(err)
		}
		o.Archive = declareLegacyFixture(t, o.Archive, "w1", file, recs)
	}

	commitRecs("seg-shared.ndjson", []capture.Record{
		synthRecord(t, sessA, tOlder, 0),
		synthRecord(t, sessA, tOlder.Add(time.Millisecond), 1),
		synthRecord(t, sessB, tRecent, 2),
		synthRecord(t, sessA, tRecent.Add(time.Millisecond), 3),
		synthRecord(t, sessB, tRecent.Add(2*time.Millisecond), 4),
	})
	commitRecs("seg-alpha.ndjson", []capture.Record{
		synthRecord(t, sessA, tOlder.Add(2*time.Millisecond), 5),
	})

	// archivedPackets itself must return exact per-session counts, never whole shared segment total.
	if got, ok := archivedPackets(o, "w1", sessA); !ok || got != 4 {
		t.Errorf("archivedPackets(%s) = (%d, %v), want (4, true)", sessA, got, ok)
	}
	if got, ok := archivedPackets(o, "w1", sessB); !ok || got != 2 {
		t.Errorf("archivedPackets(%s) = (%d, %v), want (2, true)", sessB, got, ok)
	}

	live = liveResp{}
	e.call(t, "GET", "/api/monitor/live?window=60", nil, &live)
	if len(live.Intervals) != overlayIntervals {
		t.Fatalf("len(intervals) = %d, want %d", len(live.Intervals), overlayIntervals)
	}
	bySess := map[string]monCommand{}
	for _, c := range live.Commands {
		bySess[c.Session] = c
	}

	sumInts := func(xs []int) int {
		s := 0
		for _, v := range xs {
			s += v
		}
		return s
	}
	nonZeroCount := func(xs []int) int {
		n := 0
		for _, v := range xs {
			if v > 0 {
				n++
			}
		}
		return n
	}

	ca := bySess[sessA]
	if ca.Packets == nil || *ca.Packets != 4 {
		t.Errorf("alpha packets = %v, want 4", ca.Packets)
	}
	if len(ca.IntervalPackets) != overlayIntervals || sumInts(ca.IntervalPackets) != 4 || nonZeroCount(ca.IntervalPackets) != 2 {
		t.Errorf("alpha interval_packets = %v, want len=12 sum=4 across 2 intervals", ca.IntervalPackets)
	}
	// Recent interval (last bin) has 1 packet for alpha, older bin has 3.
	if ca.IntervalPackets[overlayIntervals-1] != 1 {
		t.Errorf("alpha last interval packets = %d, want 1 (%v)", ca.IntervalPackets[overlayIntervals-1], ca.IntervalPackets)
	}

	cb := bySess[sessB]
	if cb.Packets == nil || *cb.Packets != 2 {
		t.Errorf("beta packets = %v, want 2", cb.Packets)
	}
	if len(cb.IntervalPackets) != overlayIntervals || sumInts(cb.IntervalPackets) != 2 || cb.IntervalPackets[overlayIntervals-1] != 2 {
		t.Errorf("beta interval_packets = %v, want sum=2 in last bin", cb.IntervalPackets)
	}

	// Top-level intervals aggregate across commands in each bin.
	totalIvPkts := 0
	for _, iv := range live.Intervals {
		totalIvPkts += iv.Packets
	}
	if totalIvPkts != 6 || live.Intervals[overlayIntervals-1].Packets != 3 {
		t.Errorf("intervals = %+v, want total=6 and last=3", live.Intervals)
	}
}

func TestMonitorSPARouteInBundle(t *testing.T) {
	srv := noBackend(t)
	status, _, page := body(t, srv.URL+"/monitor")
	if status != http.StatusOK {
		t.Fatalf("GET /monitor = %d", status)
	}
	for _, want := range []string{`<div id="root"></div>`, `/assets/dist/app.css`, `/assets/dist/app.js`} {
		if !strings.Contains(page, want) {
			t.Errorf("/monitor SPA shell lacks %q", want)
		}
	}

	status, _, js := body(t, srv.URL+"/assets/dist/app.js")
	if status != http.StatusOK || len(js) == 0 {
		t.Fatalf("GET /assets/dist/app.js = %d (len=%d)", status, len(js))
	}
	for _, want := range []string{
		"Monitor data",
		"/api/monitor/live",
		"/api/monitor/history",
		"/api/monitor/config",
		"/api/monitor/jobs",
		"/api/monitor/settings",
		"/ws/monitor",
		"Probe types",
		"Monitor agent",
		"A monitor job is already active",
		"Select all online",
		"/assets/vendor/chartjs/chart.umd.js",
		"DNS query name",
		"Packets in interval",
		"Semantic zoom",
	} {
		if !strings.Contains(js, want) {
			t.Errorf("SPA bundle lacks %q", want)
		}
	}
	for _, outOfScope := range []string{
		"Preview with sample data",
		"Embedded Grafana frame placeholder",
	} {
		if strings.Contains(js, outOfScope) {
			t.Errorf("SPA bundle unexpectedly contains out-of-scope copy %q", outOfScope)
		}
	}
}

func TestMonitorHistoryAutoStepAndAggregateMean(t *testing.T) {
	vmSrv := startPanelFakeVM(t)
	e := newObsEnv(t, func(_ *obsEnv, o *fleet.Observe) {
		vm, err := monitor.NewVMStore(monitor.VMStoreConfig{Addr: vmSrv.URL, Retention: "90d"})
		if err != nil {
			t.Fatal(err)
		}
		o.Store = vm
	})
	e.waitState("mon1", fleet.StateOnline)

	var created struct{ Job monitor.Job }
	if code, _ := e.req("POST", "/api/monitor/jobs", map[string]any{
		"url":         "https://hist.example.test/health",
		"ip":          "198.51.100.30",
		"agent":       "mon1",
		"probe_types": []string{"icmp", "http"},
	}, &created); code != http.StatusCreated {
		t.Fatalf("create job = %d", code)
	}
	job := created.Job
	icmpTarget := job.ID + "/icmp"
	httpTarget := job.ID + "/http/0"

	now := time.Now().UTC().Truncate(time.Second)
	t1 := now.Add(-48 * time.Hour)
	t2 := now.Add(-2 * time.Hour)
	e.link("mon1").h(context.Background(), monDataEnvelope(t, 1,
		probe.Result{TargetID: icmpTarget, Type: probe.TypeICMP, Time: t1, OK: true, Latency: 10 * time.Millisecond},
		probe.Result{TargetID: httpTarget, Type: probe.TypeHTTP, Time: t1, OK: true, Latency: 30 * time.Millisecond, Status: 200},
		probe.Result{TargetID: icmpTarget, Type: probe.TypeICMP, Time: t2, OK: true, Latency: 20 * time.Millisecond},
	))

	// step=auto over 7d selects a coarse step (3600s for max_points=168) and aggregate=mean merges series.
	q := url.Values{}
	q.Set("metric", "latency_ms")
	q.Set("from", now.Add(-7*24*time.Hour).Format(time.RFC3339Nano))
	q.Set("to", now.Add(time.Minute).Format(time.RFC3339Nano))
	q.Set("step", "auto")
	q.Set("max_points", "168")
	q.Set("aggregate", "mean")
	var hist struct {
		Metric  string                  `json:"metric"`
		StepSec float64                 `json:"step_sec"`
		Series  []monitor.HistorySeries `json:"series"`
	}
	if code, _ := e.req("GET", "/api/monitor/history?"+q.Encode(), nil, &hist); code != http.StatusOK {
		t.Fatalf("history auto/mean = %d", code)
	}
	if hist.StepSec < 3600 {
		t.Errorf("7d auto step_sec = %v, want >= 3600", hist.StepSec)
	}
	if len(hist.Series) != 1 || hist.Series[0].Target != "merged" || hist.Series[0].Agent != "all" {
		t.Fatalf("merged series = %+v, want 1 merged series", hist.Series)
	}
	if len(hist.Series[0].Points) != 2 {
		t.Fatalf("merged points = %+v, want 2 points", hist.Series[0].Points)
	}
	if hist.Series[0].Points[0].Value != 20 || hist.Series[0].Points[1].Value != 20 {
		t.Errorf("merged point values = %+v, want [20, 20]", hist.Series[0].Points)
	}

	// Finer range (1h) with step=auto picks a finer step (<= 60s).
	q.Set("from", now.Add(-time.Hour).Format(time.RFC3339Nano))
	q.Set("max_points", "120")
	q.Del("aggregate")
	hist = struct {
		Metric  string                  `json:"metric"`
		StepSec float64                 `json:"step_sec"`
		Series  []monitor.HistorySeries `json:"series"`
	}{}
	if code, _ := e.req("GET", "/api/monitor/history?"+q.Encode(), nil, &hist); code != http.StatusOK {
		t.Fatalf("1h auto history = %d", code)
	}
	if hist.StepSec <= 0 || hist.StepSec > 60 {
		t.Errorf("1h auto step_sec = %v, want in (0, 60]", hist.StepSec)
	}

	// Validation of max_points and aggregate.
	for _, bad := range []string{
		"/api/monitor/history?step=auto&max_points=5",
		"/api/monitor/history?step=auto&max_points=abc",
		"/api/monitor/history?aggregate=median",
	} {
		if code, _ := e.req("GET", bad, nil, nil); code != http.StatusBadRequest {
			t.Errorf("GET %s = %d, want 400", bad, code)
		}
	}
}

func TestMonitorUpdateJobInPlaceAndOrderedPush(t *testing.T) {
	e := newObsEnv(t, func(e *obsEnv, _ *fleet.Observe) {
		for _, mc := range []registry.Machine{
			{ID: "mon2", Role: registry.RoleMonitor, PrivateIPs: []string{"10.0.0.4"}, Provisioned: true},
			{ID: "mon3", Role: registry.RoleMonitor, PrivateIPs: []string{"10.0.0.5"}, Provisioned: true},
		} {
			if err := e.reg.Add(mc); err != nil {
				t.Fatal(err)
			}
		}
	})
	e.waitState("mon1", fleet.StateOnline)
	e.waitState("mon2", fleet.StateOnline)
	e.waitState("mon3", fleet.StateOnline)
	if err := e.reg.Add(registry.Machine{
		ID: "mon-off", Role: registry.RoleMonitor, PrivateIPs: []string{"10.0.0.99"}, Provisioned: true,
	}); err != nil {
		t.Fatal(err)
	}

	// Explicit paths on create must not inject an unwanted "/".
	var created struct{ Job monitor.Job }
	if code, _ := e.req("POST", "/api/monitor/jobs", map[string]any{
		"url":         "https://v1.example.test",
		"ip":          "198.51.100.10",
		"agents":      []string{"mon1", "mon2"},
		"paths":       []string{"/health"},
		"probe_types": []string{"icmp", "http"},
		"interval_ms": 1500,
	}, &created); code != http.StatusCreated {
		t.Fatalf("create job = %d", code)
	}
	job := created.Job
	if len(job.Paths) != 1 || job.Paths[0] != "/health" {
		t.Fatalf("created paths = %v, want [/health]", job.Paths)
	}

	// Update in place: single-active-job lock is NOT triggered; agents diff mon1 (removed), mon2 (kept), mon3 (added);
	// omitted interval_ms keeps the uniform 1500ms override across new targets.
	var updated struct{ Job monitor.Job }
	if code, _ := e.req("POST", "/api/monitor/jobs/"+job.ID, map[string]any{
		"url":         "https://v1.example.test",
		"ip":          "198.51.100.10",
		"agents":      []string{"mon2", "mon3"},
		"paths":       []string{"/ready", "/metrics"},
		"probe_types": []string{"icmp", "http", "dns"},
	}, &updated); code != http.StatusOK {
		t.Fatalf("update job = %d", code)
	}
	if updated.Job.ID != job.ID || !updated.Job.CreatedAt.Equal(job.CreatedAt) {
		t.Errorf("job identity changed: got %+v, want ID=%s CreatedAt=%v", updated.Job, job.ID, job.CreatedAt)
	}
	if updated.Job.HistoryKey != job.HistoryKey || updated.Job.IP != job.IP || updated.Job.Origin != job.Origin {
		t.Errorf("target identity changed: HistoryKey = %q, want %q", updated.Job.HistoryKey, job.HistoryKey)
	}
	if len(updated.Job.Paths) != 2 || updated.Job.Paths[0] != "/ready" || updated.Job.Paths[1] != "/metrics" {
		t.Errorf("updated paths = %v, want [/ready /metrics]", updated.Job.Paths)
	}
	if len(updated.Job.Targets) != 8 {
		t.Fatalf("updated targets = %d, want 8 (2 agents x 4 targets)", len(updated.Job.Targets))
	}
	for _, at := range updated.Job.Targets {
		if at.Target.IntervalMS != 1500 {
			t.Errorf("target %+v lost interval override 1500", at.Target)
		}
	}

	lastConfig := func(id string) probe.Config {
		t.Helper()
		cfgs := e.link(id).sentOfType(channel.TypeMonConfig)
		if len(cfgs) == 0 {
			t.Fatalf("%s received no mon-config", id)
		}
		var cfg probe.Config
		if err := json.Unmarshal(cfgs[len(cfgs)-1].Payload, &cfg); err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	if cfg := lastConfig("mon1"); len(cfg.Targets) != 0 {
		t.Errorf("removed mon1 last config targets = %+v, want empty", cfg.Targets)
	}
	if cfg := lastConfig("mon2"); len(cfg.Targets) != 4 {
		t.Errorf("kept mon2 last config targets = %d, want 4", len(cfg.Targets))
	}
	if cfg := lastConfig("mon3"); len(cfg.Targets) != 4 {
		t.Errorf("added mon3 last config targets = %d, want 4", len(cfg.Targets))
	}

	// Explicit interval_ms > 0 updates override; explicit 0 clears it.
	updated = struct{ Job monitor.Job }{}
	if code, _ := e.req("POST", "/api/monitor/jobs/"+job.ID, map[string]any{
		"url":         "https://v1.example.test",
		"ip":          "198.51.100.10",
		"agents":      []string{"mon2", "mon3"},
		"paths":       []string{"/ready"},
		"probe_types": []string{"icmp", "http"},
		"interval_ms": 2500,
	}, &updated); code != http.StatusOK {
		t.Fatalf("update with interval_ms=2500 = %d", code)
	}
	for _, at := range updated.Job.Targets {
		if at.Target.IntervalMS != 2500 {
			t.Errorf("expected IntervalMS=2500 on %+v", at.Target)
		}
	}
	updated = struct{ Job monitor.Job }{}
	if code, _ := e.req("POST", "/api/monitor/jobs/"+job.ID, map[string]any{
		"url":         "https://v1.example.test",
		"ip":          "198.51.100.10",
		"agents":      []string{"mon2", "mon3"},
		"paths":       []string{"/ready"},
		"probe_types": []string{"icmp", "http"},
		"interval_ms": 0,
	}, &updated); code != http.StatusOK {
		t.Fatalf("update with interval_ms=0 = %d", code)
	}
	for _, at := range updated.Job.Targets {
		if at.Target.IntervalMS != 0 {
			t.Errorf("expected IntervalMS=0 on %+v", at.Target)
		}
	}

	// Validation errors and 404 leave the active job untouched.
	if code, _ := e.req("POST", "/api/monitor/jobs/mj-9999", map[string]any{
		"ip": "198.51.100.20", "agents": []string{"mon2"},
	}, nil); code != http.StatusNotFound {
		t.Errorf("update unknown job = %d, want 404", code)
	}
	for _, bad := range []map[string]any{
		{"ip": "bad-ip", "agents": []string{"mon2"}},
		{"ip": "198.51.100.10", "agents": []string{"mon-off"}},
		{"ip": "198.51.100.10", "agents": []string{"does-not-exist"}},
		{"ip": "198.51.100.10", "agents": []string{"w1"}},
		{"ip": "198.51.100.10", "agents": []string{"mon2"}, "interval_ms": 100},
		// Target identity is immutable: a different ip, origin, dns name or dns server is refused.
		{"url": "https://v1.example.test", "ip": "198.51.100.20", "agents": []string{"mon2"}},
		{"url": "https://v2.example.test", "ip": "198.51.100.10", "agents": []string{"mon2"}},
		{"url": "https://v1.example.test", "ip": "198.51.100.10", "agents": []string{"mon2"}, "dns_name": "other.example.test"},
		{"url": "https://v1.example.test", "ip": "198.51.100.10", "agents": []string{"mon2"}, "dns_server": "198.51.100.53"},
	} {
		if code, _ := e.req("POST", "/api/monitor/jobs/"+job.ID, bad, nil); code != http.StatusBadRequest {
			t.Errorf("POST /api/monitor/jobs/%s %v = %d, want 400", job.ID, bad, code)
		}
	}
	cur, _ := e.obs.Jobs.Get(job.ID)
	if len(cur.Agents) != 2 || cur.Agents[0] != "mon2" || cur.Agents[1] != "mon3" {
		t.Errorf("failed update mutated job agents: %+v", cur.Agents)
	}
}

func TestPushMonitorConfigsOrderedSequence(t *testing.T) {
	reg := registry.New()
	for _, id := range []string{"mon1", "mon2", "mon3"} {
		if err := reg.Add(registry.Machine{ID: id, Role: registry.RoleMonitor, PrivateIPs: []string{"10.0.0.1"}, Provisioned: true}); err != nil {
			t.Fatal(err)
		}
	}
	gate, err := exe.NewGate([]byte("test-secret"), nil)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var pushOrder []string
	m, err := fleet.New(fleet.Config{
		Registry:     reg,
		Gate:         gate,
		PollInterval: 10 * time.Millisecond,
		NewLink: func(mc registry.Machine, _ channel.Handler) (fleet.Link, error) {
			l := &obsLink{up: true}
			return &orderRecordingLink{obsLink: l, id: mc.ID, mu: &mu, order: &pushOrder}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	jobs, err := monitor.OpenJobs(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := jobs.Create(monitor.Spec{IP: "198.51.100.1"}, []string{"mon3"}); err != nil {
		t.Fatal(err)
	}
	m.SetMonitor(fleet.MonitorSource{ConfigFor: jobs.ConfigFor})
	ctx, cancel := context.WithCancel(context.Background())
	m.Start(ctx)
	t.Cleanup(func() { cancel(); m.Close() })

	// Wait for all 3 links to become online, then clear recorded initial pushes.
	eventually(t, "all 3 monitors online", func() bool {
		for _, id := range []string{"mon1", "mon2", "mon3"} {
			info, ok := m.Machine(id)
			if !ok || info.State != fleet.StateOnline {
				return false
			}
		}
		return true
	})
	mu.Lock()
	pushOrder = nil
	mu.Unlock()

	m.PushMonitorConfigsOrdered(context.Background(), []string{"mon3"}, []string{"mon2"}, []string{"mon1"})
	mu.Lock()
	got := append([]string(nil), pushOrder...)
	mu.Unlock()
	if len(got) != 3 || got[0] != "mon3" || got[1] != "mon2" || got[2] != "mon1" {
		t.Fatalf("push order = %v, want [mon3 mon2 mon1]", got)
	}
}

type orderRecordingLink struct {
	*obsLink
	id    string
	mu    *sync.Mutex
	order *[]string
}

func (l *orderRecordingLink) Send(ctx context.Context, env channel.Envelope) error {
	if env.Type == channel.TypeMonConfig {
		l.mu.Lock()
		*l.order = append(*l.order, l.id)
		l.mu.Unlock()
	}
	return l.obsLink.Send(ctx, env)
}
