package monitor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/channel"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/probe"
)

func openJobs(t *testing.T) (*Jobs, string) {
	t.Helper()
	dir := t.TempDir()
	j, err := OpenJobs(dir)
	if err != nil {
		t.Fatal(err)
	}
	return j, dir
}

// clearJobs deletes every job so a test can create another one (only one job
// may be active at a time).
func clearJobs(t *testing.T, j *Jobs) {
	t.Helper()
	for _, job := range j.List() {
		if err := j.Delete(job.ID); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCreateRequiresIPAndAllowsOptionalOrigin(t *testing.T) {
	j, _ := openJobs(t)

	if _, err := j.Create(Spec{Origin: "https://app.example.com"}, []string{"mon-a"}); !errors.Is(err, ErrIPRequired) {
		t.Errorf("missing ip: %v, want ErrIPRequired", err)
	}
	if _, err := j.Create(Spec{IP: "not-an-ip"}, []string{"mon-a"}); !errors.Is(err, ErrBadIP) {
		t.Errorf("bad ip: %v, want ErrBadIP", err)
	}
	for _, bad := range []string{"app.example.com", "ftp://x:21", "https://", "https://h:99999", "https://h/path"} {
		if _, err := j.Create(Spec{IP: "10.0.0.1", Origin: bad}, []string{"mon-a"}); !errors.Is(err, ErrBadOrigin) {
			t.Errorf("origin %q: %v, want ErrBadOrigin", bad, err)
		}
	}
	if _, err := j.Create(Spec{IP: "10.0.0.1", Paths: []string{"/x"}}, []string{"mon-a"}); !errors.Is(err, ErrPathNeedsOrg) {
		t.Errorf("path without origin: %v", err)
	}
	if _, err := j.Create(Spec{IP: "10.0.0.1", Origin: "https://h", Paths: []string{"nope"}}, []string{"mon-a"}); !errors.Is(err, ErrBadPath) {
		t.Errorf("bad path: %v", err)
	}
	if len(j.List()) != 0 {
		t.Fatalf("failed creates left jobs behind: %+v", j.List())
	}

	// ip only: valid, ICMP only.
	only, err := j.Create(Spec{IP: "10.0.0.1"}, []string{"mon-a"})
	if err != nil {
		t.Fatal(err)
	}
	if only.Origin != "" || len(only.Targets) != 1 || only.Targets[0].Target.Type != probe.TypeICMP || only.Targets[0].Agent != "mon-a" {
		t.Errorf("ip-only job = %+v", only)
	}

	// ip + origin: origin normalised (port filled in), tcp + http + icmp, all on mon-b.
	clearJobs(t, j)
	full, err := j.Create(Spec{IP: "10.0.0.1", Origin: "HTTPS://App.Example.com"}, []string{"mon-b"})
	if err != nil {
		t.Fatal(err)
	}
	if full.Origin != "https://app.example.com:443" || full.HistoryKey != "10.0.0.1|https://app.example.com:443" {
		t.Errorf("origin/key = %q / %q", full.Origin, full.HistoryKey)
	}
	types := map[probe.Type]int{}
	for _, at := range full.Targets {
		types[at.Target.Type]++
		if at.Target.IP != "10.0.0.1" && at.Target.Type != probe.TypeICMP {
			t.Errorf("target %+v should dial the job ip", at.Target)
		}
	}
	if types[probe.TypeICMP] != 1 || types[probe.TypeTCP] != 1 || types[probe.TypeHTTP] != 1 {
		t.Errorf("target types = %v", types)
	}
	if full.Targets[1].Target.Address != "app.example.com:443" || full.Targets[2].Target.Address != "https://app.example.com:443/" {
		t.Errorf("target addresses: %+v", full.Targets)
	}
}

func TestDNSTargetCreationAndValidation(t *testing.T) {
	j, dir := openJobs(t)

	// Validation failures for probe_types / dns fields leave no job behind.
	if _, err := j.Create(Spec{IP: "10.0.0.1", ProbeTypes: []probe.Type{"bogus"}}, []string{"mon-a"}); !errors.Is(err, ErrBadProbeType) {
		t.Errorf("bad probe type: %v, want ErrBadProbeType", err)
	}
	if _, err := j.Create(Spec{IP: "10.0.0.1", ProbeTypes: []probe.Type{probe.TypeTCP}}, []string{"mon-a"}); !errors.Is(err, ErrOriginRequired) {
		t.Errorf("tcp without origin: %v, want ErrOriginRequired", err)
	}
	if _, err := j.Create(Spec{IP: "10.0.0.1", ProbeTypes: []probe.Type{probe.TypeHTTP}}, []string{"mon-a"}); !errors.Is(err, ErrOriginRequired) {
		t.Errorf("http without origin: %v, want ErrOriginRequired", err)
	}
	if _, err := j.Create(Spec{IP: "10.0.0.1", ProbeTypes: []probe.Type{probe.TypeDNS}}, []string{"mon-a"}); !errors.Is(err, ErrDNSNameRequired) {
		t.Errorf("dns without name or origin: %v, want ErrDNSNameRequired", err)
	}
	if _, err := j.Create(Spec{IP: "10.0.0.1", Origin: "https://shop.example.test", ProbeTypes: []probe.Type{probe.TypeDNS}, DNSServer: "bad:99999"}, []string{"mon-a"}); !errors.Is(err, ErrBadDNSServer) {
		t.Errorf("bad dns server: %v, want ErrBadDNSServer", err)
	}
	if len(j.List()) != 0 {
		t.Fatalf("failed creates left jobs behind: %+v", j.List())
	}

	// Origin + DNS-only target derives query name from Origin hostname.
	clearJobs(t, j)
	dnsFromOrigin, err := j.Create(Spec{
		IP:         "10.0.0.1",
		Origin:     "https://Shop.Example.test",
		ProbeTypes: []probe.Type{probe.TypeDNS},
	}, []string{"mon-a"})
	if err != nil {
		t.Fatal(err)
	}
	if len(dnsFromOrigin.Targets) != 1 {
		t.Fatalf("targets = %+v, want 1 dns target", dnsFromOrigin.Targets)
	}
	tg := dnsFromOrigin.Targets[0].Target
	if tg.Type != probe.TypeDNS || tg.Address != "shop.example.test" || tg.Server != "" || tg.ID != dnsFromOrigin.ID+"/dns" {
		t.Errorf("dns target = %+v", tg)
	}
	if hk, ok := j.HistoryKeyFor(tg.ID); !ok || hk != dnsFromOrigin.HistoryKey {
		t.Errorf("HistoryKeyFor(%s) = %q, %v", tg.ID, hk, ok)
	}

	// DNS-only job without Origin uses DNSName and does not collide with IP-only ICMP job.
	clearJobs(t, j)
	if _, err := j.Create(Spec{IP: "10.0.0.2"}, []string{"mon-b"}); err != nil {
		t.Fatalf("ip-only icmp job: %v", err)
	}
	clearJobs(t, j)
	dnsNoOrigin, err := j.Create(Spec{
		IP:         "10.0.0.2",
		ProbeTypes: []probe.Type{probe.TypeDNS},
		DNSName:    "DNS.Example.Test.",
		DNSServer:  "10.0.0.2",
	}, []string{"mon-c"})
	if err != nil {
		t.Fatalf("dns-only without origin: %v", err)
	}
	if dnsNoOrigin.HistoryKey != "10.0.0.2|dns://dns.example.test" {
		t.Errorf("HistoryKey = %q", dnsNoOrigin.HistoryKey)
	}
	if dt := dnsNoOrigin.Targets[0].Target; dt.Type != probe.TypeDNS || dt.Address != "dns.example.test" || dt.Server != "10.0.0.2:53" {
		t.Errorf("dnsNoOrigin target = %+v", dt)
	}

	// All four probe types (icmp, tcp, http, dns) together on one selected agent.
	clearJobs(t, j)
	all4, err := j.Create(Spec{
		IP:         "10.0.0.3",
		Origin:     "https://api.example.test",
		Paths:      []string{"/health"},
		ProbeTypes: []probe.Type{probe.TypeICMP, probe.TypeTCP, probe.TypeHTTP, probe.TypeDNS, probe.TypeDNS},
		DNSServer:  "198.51.100.53:5353",
	}, []string{"mon-d"})
	if err != nil {
		t.Fatal(err)
	}
	if len(all4.Targets) != 4 {
		t.Fatalf("all4 targets = %d (%+v), want 4 (deduped)", len(all4.Targets), all4.Targets)
	}
	gotTypes := map[probe.Type]probe.Target{}
	for _, at := range all4.Targets {
		gotTypes[at.Target.Type] = at.Target
	}
	for _, want := range []probe.Type{probe.TypeICMP, probe.TypeTCP, probe.TypeHTTP, probe.TypeDNS} {
		if _, ok := gotTypes[want]; !ok {
			t.Errorf("missing probe type %s in %+v", want, all4.Targets)
		}
	}
	if gotTypes[probe.TypeDNS].Server != "198.51.100.53:5353" || gotTypes[probe.TypeDNS].Address != "api.example.test" {
		t.Errorf("all4 dns target = %+v", gotTypes[probe.TypeDNS])
	}

	// Persistence round-trip preserves ProbeTypes, DNSName, DNSServer, and DNS targets.
	re, err := OpenJobs(dir)
	if err != nil {
		t.Fatal(err)
	}
	reloaded, ok := re.Get(all4.ID)
	if !ok || reloaded.DNSServer != "198.51.100.53:5353" || len(reloaded.Targets) != 4 || len(reloaded.ProbeTypes) != 4 {
		t.Errorf("reloaded all4 job = %+v (ok=%v)", reloaded, ok)
	}
}

func TestSingleActiveJobLockAndAddPath(t *testing.T) {
	j, _ := openJobs(t)
	first, err := j.Create(Spec{IP: "10.0.0.1", Origin: "https://app.example.com"}, []string{"mon-a", "mon-b"})
	if err != nil {
		t.Fatal(err)
	}
	if active, ok := j.Active(); !ok || active.ID != first.ID {
		t.Errorf("Active = %+v, %v", active, ok)
	}

	// Any second create is refused with the lock error naming the holder,
	// whatever its target or agents: same (ip, origin), a different one, other agents.
	for _, other := range []Spec{
		{IP: "10.0.0.1", Origin: "https://app.example.com"},
		{IP: "10.0.0.2", Origin: "https://app.example.com"},
		{IP: "10.0.0.1"},
	} {
		_, err := j.Create(other, []string{"mon-c"})
		var ae *ActiveJobError
		if !errors.Is(err, ErrMonitorActive) || !errors.As(err, &ae) || ae.Active.ID != first.ID {
			t.Errorf("Create(%+v) = %v, want ActiveJobError for %s", other, err, first.ID)
		}
	}
	if n := len(j.List()); n != 1 {
		t.Errorf("jobs after refused creates = %d, want 1", n)
	}

	// Multiple paths of the same origin live in the one job, on every agent.
	more, err := j.AddPath(first.ID, "/health?full=1")
	if err != nil {
		t.Fatal(err)
	}
	if len(more.Paths) != 2 || more.Paths[1] != "/health?full=1" {
		t.Errorf("paths = %v", more.Paths)
	}
	perAgent := map[string]int{}
	for _, at := range more.Targets {
		perAgent[at.Agent]++
	}
	if len(perAgent) != 2 || perAgent["mon-a"] != perAgent["mon-b"] || perAgent["mon-a"] != 4 {
		t.Errorf("AddPath targets per agent = %v, want 4 each on mon-a and mon-b", perAgent)
	}
	if again, _ := j.AddPath(first.ID, "/health?full=1"); len(again.Paths) != 2 {
		t.Errorf("adding an existing path duplicated it: %v", again.Paths)
	}
	if _, err := j.AddPath("mj-9999", "/x"); !errors.Is(err, ErrNotFound) {
		t.Errorf("AddPath unknown job: %v", err)
	}
	if got, ok := j.Find("10.0.0.1", "https://app.example.com:443"); !ok || got.ID != first.ID {
		t.Errorf("Find = %+v, %v", got, ok)
	}

	// Delete releases the lock; the history of the identity continues.
	if err := j.Delete(first.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok := j.Active(); ok {
		t.Error("Active after delete")
	}
	for _, ok := range []Spec{
		{IP: "10.0.0.2", Origin: "https://app.example.com"},
		{IP: "10.0.0.1", Origin: "https://api.example.com"},
		{IP: "10.0.0.1", Origin: "https://app.example.com:8443"},
		{IP: "10.0.0.1", Origin: "http://app.example.com"},
		{IP: "10.0.0.1"},
	} {
		clearJobs(t, j)
		if _, err := j.Create(ok, []string{"mon-a"}); err != nil {
			t.Errorf("Create(%+v) = %v, want ok", ok, err)
		}
	}
}

func TestConcurrentCreatesAdmitExactlyOneJob(t *testing.T) {
	j, _ := openJobs(t)
	const n = 8
	var wg sync.WaitGroup
	var mu sync.Mutex
	won, refused := 0, 0
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, err := j.Create(Spec{IP: fmt.Sprintf("10.0.1.%d", i+1)}, []string{"mon-a", "mon-b"})
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				won++
			case errors.Is(err, ErrMonitorActive):
				refused++
			default:
				t.Errorf("Create: %v", err)
			}
		}(i)
	}
	wg.Wait()
	if won != 1 || refused != n-1 || len(j.List()) != 1 {
		t.Errorf("won=%d refused=%d jobs=%d, want 1/%d/1", won, refused, len(j.List()), n-1)
	}
}

func TestMultiAgentCreateExpandsTargetsPerAgent(t *testing.T) {
	j, dir := openJobs(t)
	job, err := j.Create(Spec{IP: "10.0.0.1", Origin: "https://a.example.com", ProbeTypes: []probe.Type{probe.TypeICMP, probe.TypeTCP, probe.TypeHTTP}},
		[]string{" mon-b ", "mon-a", "mon-b", ""})
	if err != nil {
		t.Fatal(err)
	}
	if len(job.Agents) != 2 || job.Agents[0] != "mon-b" || job.Agents[1] != "mon-a" {
		t.Fatalf("Agents = %v, want [mon-b mon-a] (trimmed, deduped, order kept)", job.Agents)
	}
	if len(job.Targets) != 6 {
		t.Fatalf("targets = %d, want 3 per agent x 2 agents", len(job.Targets))
	}
	ids := func(agent string) []string {
		var out []string
		for _, tg := range j.ConfigFor(agent).Targets {
			out = append(out, tg.ID)
		}
		return out
	}
	a, b := ids("mon-a"), ids("mon-b")
	if len(a) != 3 || fmt.Sprint(a) != fmt.Sprint(b) {
		t.Errorf("ConfigFor targets differ per agent: a=%v b=%v", a, b)
	}
	if got := ids("mon-z"); len(got) != 0 {
		t.Errorf("unselected agent got targets: %v", got)
	}
	if load := j.AgentLoad(); load["mon-a"] != 3 || load["mon-b"] != 3 {
		t.Errorf("AgentLoad = %v", load)
	}

	// No agents: refused, nothing created.
	clearJobs(t, j)
	for _, none := range [][]string{nil, {}, {"", "  "}} {
		if _, err := j.Create(Spec{IP: "10.0.0.2"}, none); !errors.Is(err, ErrNoMonitorAgent) {
			t.Errorf("Create with agents %q = %v, want ErrNoMonitorAgent", none, err)
		}
	}
	if len(j.List()) != 0 {
		t.Error("a refused create left a job behind")
	}

	// The per-target frequency override reaches the copy on every agent.
	job, err = j.Create(Spec{IP: "10.0.0.3", Origin: "https://c.example.com"}, []string{"mon-a", "mon-b"})
	if err != nil {
		t.Fatal(err)
	}
	if err := j.SetTargetInterval(job.ID, job.ID+"/icmp", 1500*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	for _, ag := range []string{"mon-a", "mon-b"} {
		found := false
		for _, tg := range j.ConfigFor(ag).Targets {
			if tg.ID == job.ID+"/icmp" {
				found = true
				if tg.IntervalMS != 1500 {
					t.Errorf("%s icmp interval = %d, want 1500", ag, tg.IntervalMS)
				}
			}
		}
		if !found {
			t.Errorf("%s has no icmp target", ag)
		}
	}

	// Persistence keeps Agents; a legacy file without them derives them from the targets.
	re, err := OpenJobs(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := re.Get(job.ID); len(got.Agents) != 2 {
		t.Errorf("reloaded Agents = %v", got.Agents)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "monitor", JobsFileName))
	if err != nil {
		t.Fatal(err)
	}
	legacy := strings.Replace(string(raw), `"agents": [`, `"agents_x": [`, 1)
	if err := os.WriteFile(filepath.Join(dir, "monitor", JobsFileName), []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	re2, err := OpenJobs(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := re2.Get(job.ID); len(got.Agents) != 2 {
		t.Errorf("legacy-derived Agents = %v, want 2", got.Agents)
	}
}

func TestLegacyMultiJobFileLoadsButRefusesCreate(t *testing.T) {
	j, dir := openJobs(t)
	if _, err := j.Create(Spec{IP: "10.0.0.1"}, []string{"mon-a"}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "monitor", JobsFileName))
	if err != nil {
		t.Fatal(err)
	}
	// Forge a second job the way an old (multi-job) version could have left it.
	var f jobsFile
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	second := f.Jobs[0]
	second.ID, second.IP, second.HistoryKey = "mj-0002", "10.0.0.9", HistoryKey("10.0.0.9", "")
	f.Jobs = append(f.Jobs, second)
	out, _ := json.Marshal(f)
	if err := os.WriteFile(filepath.Join(dir, "monitor", JobsFileName), out, 0o600); err != nil {
		t.Fatal(err)
	}
	re, err := OpenJobs(dir)
	if err != nil {
		t.Fatalf("legacy multi-job file must load: %v", err)
	}
	if len(re.List()) != 2 {
		t.Fatalf("jobs = %d, want 2", len(re.List()))
	}
	if _, err := re.Create(Spec{IP: "10.0.0.5"}, []string{"mon-a"}); !errors.Is(err, ErrMonitorActive) {
		t.Errorf("create with legacy jobs present = %v", err)
	}
	for _, jb := range re.List() {
		if err := re.Delete(jb.ID); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := re.Create(Spec{IP: "10.0.0.5"}, []string{"mon-a"}); err != nil {
		t.Errorf("create after clearing: %v", err)
	}
}

func TestSpecFromURL(t *testing.T) {
	s, err := SpecFromURL("10.0.0.1", "https://App.Example.com/a/b?x=1")
	if err != nil {
		t.Fatal(err)
	}
	if s.Origin != "https://app.example.com:443" || len(s.Paths) != 1 || s.Paths[0] != "/a/b?x=1" {
		t.Errorf("SpecFromURL = %+v", s)
	}
	if s, err := SpecFromURL("10.0.0.1", ""); err != nil || s.Origin != "" || len(s.Paths) != 0 {
		t.Errorf("empty url = %+v, %v", s, err)
	}
	if _, err := SpecFromURL("10.0.0.1", "gopher://x"); !errors.Is(err, ErrBadOrigin) {
		t.Errorf("bad scheme: %v", err)
	}
}

func TestNoPerAgentTargetCapAndConfigForAgent(t *testing.T) {
	j, _ := openJobs(t)
	// The old 10-targets-per-agent cap is gone: icmp + tcp + 11 http paths is fine.
	var paths []string
	for i := 1; i <= 11; i++ {
		paths = append(paths, fmt.Sprintf("/p%d", i))
	}
	a, err := j.Create(Spec{IP: "10.0.0.1", Origin: "https://a.example.com", Paths: paths}, []string{"mon-a"})
	if err != nil {
		t.Fatalf("13-target job: %v", err)
	}
	if len(a.Targets) != 13 {
		t.Fatalf("job targets = %d, want 13", len(a.Targets))
	}
	if _, err := j.AddPath(a.ID, "/p12"); err != nil {
		t.Errorf("AddPath past the old cap: %v", err)
	}
	// Config for an agent carries exactly its targets plus the server settings.
	cfg := j.ConfigFor("mon-a")
	if len(cfg.Targets) != 14 || cfg.IntervalMS <= 0 || cfg.TimeoutMS[probe.TypeHTTP] <= 0 {
		t.Errorf("ConfigFor(mon-a) = %+v", cfg)
	}
	if got := j.ConfigFor("nobody"); len(got.Targets) != 0 {
		t.Errorf("ConfigFor(nobody) = %+v", got)
	}
}

func TestSettingsAndOverridesFlowIntoConfig(t *testing.T) {
	j, _ := openJobs(t)
	job, err := j.Create(Spec{IP: "10.0.0.1", Origin: "http://h.example.com"}, []string{"mon-a"})
	if err != nil {
		t.Fatal(err)
	}
	s := Settings{IntervalMS: 750, TimeoutMS: map[probe.Type]int{probe.TypeHTTP: 1234, probe.TypeTCP: 321}}
	if err := j.SetSettings(s); err != nil {
		t.Fatal(err)
	}
	if err := j.SetTargetInterval(job.ID, job.ID+"/tcp", 400*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if err := j.SetSettings(Settings{}); err == nil {
		t.Error("zero interval accepted")
	}
	cfg := j.ConfigFor("mon-a")
	if cfg.IntervalMS != 750 || cfg.TimeoutMS[probe.TypeHTTP] != 1234 || cfg.TimeoutMS[probe.TypeTCP] != 321 {
		t.Errorf("config = %+v", cfg)
	}
	var tcp probe.Target
	for _, tg := range cfg.Targets {
		if tg.Type == probe.TypeTCP {
			tcp = tg
		}
	}
	if cfg.Interval(tcp) != 400*time.Millisecond || cfg.Timeout(tcp) != 321*time.Millisecond {
		t.Errorf("tcp target interval/timeout = %v / %v", cfg.Interval(tcp), cfg.Timeout(tcp))
	}
}

func TestPersistenceRoundTrip(t *testing.T) {
	j, dir := openJobs(t)
	a, err := j.Create(Spec{IP: "10.0.0.1", Origin: "https://a.example.com", Paths: []string{"/", "/login"}}, []string{"mon-a", "mon-b"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := j.AddPath(a.ID, "/api/v1"); err != nil {
		t.Fatal(err)
	}
	if err := j.SetSettings(Settings{IntervalMS: 900, TimeoutMS: map[probe.Type]int{probe.TypeICMP: 777}}); err != nil {
		t.Fatal(err)
	}

	// Lives under <DataDir>/monitor/ (D-0006), and nothing else is left there.
	file := filepath.Join(dir, "monitor", JobsFileName)
	if _, err := os.Stat(file); err != nil {
		t.Fatalf("jobs file: %v", err)
	}
	if ents, _ := os.ReadDir(filepath.Join(dir, "monitor")); len(ents) != 1 {
		t.Errorf("monitor dir has stray files: %v", ents)
	}

	re, err := OpenJobs(dir)
	if err != nil {
		t.Fatal(err)
	}
	got := re.List()
	if len(got) != 1 {
		t.Fatalf("reloaded %d jobs, want 1: %+v", len(got), got)
	}
	want, _ := j.Get(a.ID)
	if fmt.Sprintf("%+v", got[0]) != fmt.Sprintf("%+v", want) {
		t.Errorf("round trip changed the job:\n got %+v\nwant %+v", got[0], want)
	}
	if len(got[0].Paths) != 3 || len(got[0].Agents) != 2 {
		t.Errorf("paths = %v agents = %v", got[0].Paths, got[0].Agents)
	}
	if s := re.Settings(); s.IntervalMS != 900 || s.TimeoutMS[probe.TypeICMP] != 777 {
		t.Errorf("settings = %+v", s)
	}
	// The single-job lock survives a reload.
	if _, err := re.Create(Spec{IP: "10.0.0.8"}, []string{"mon-a"}); !errors.Is(err, ErrMonitorActive) {
		t.Errorf("create after reload with an active job: %v", err)
	}
	// IDs keep counting, not restarting; the history of the deleted
	// (ip, origin) survives and is continued.
	if err := re.Delete(a.ID); err != nil {
		t.Fatal(err)
	}
	b, err := re.Create(Spec{IP: "10.0.0.2"}, []string{"mon-b"})
	if err != nil {
		t.Fatal(err)
	}
	if b.ID == a.ID {
		t.Errorf("reused id %s", b.ID)
	}
	if err := re.Delete(b.ID); err != nil {
		t.Fatal(err)
	}
	b2, err := re.Create(Spec{IP: "10.0.0.2"}, []string{"mon-b"})
	if err != nil {
		t.Fatal(err)
	}
	h := re.History("10.0.0.2", "")
	kinds := []string{}
	for _, e := range h {
		kinds = append(kinds, e.Kind)
	}
	if fmt.Sprint(kinds) != "[created deleted created]" || h[2].Job != b2.ID {
		t.Errorf("history = %v", kinds)
	}
}

func TestCorruptJobsFileIsAnError(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "monitor"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "monitor", JobsFileName), []byte("{nope"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenJobs(dir); err == nil {
		t.Error("corrupt file opened")
	}
}

func TestFailedSaveRollsBack(t *testing.T) {
	j, dir := openJobs(t)
	if _, err := j.Create(Spec{IP: "10.0.0.1"}, []string{"mon-a"}); err != nil {
		t.Fatal(err)
	}
	// Make the directory unwritable by replacing it with a file.
	mon := filepath.Join(dir, "monitor")
	if err := os.RemoveAll(mon); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mon, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := j.Create(Spec{IP: "10.0.0.2"}, []string{"mon-b"}); err == nil {
		t.Fatal("create succeeded although it could not be saved")
	}
	if n := len(j.List()); n != 1 {
		t.Errorf("memory ran ahead of disk: %d jobs", n)
	}
}

// ---- monitor data flow ----

// fakeLink is a SendFunc that can be taken down, and records what arrived. With
// bind it behaves like the main server: every batch that arrives is ingested
// into sink and acknowledged back to the flusher (after the write).
type fakeLink struct {
	mu   sync.Mutex
	up   bool
	envs []channel.Envelope

	f    *Flusher
	ing  *Ingestor
	sink *MemorySink
}

// bind makes the link an acking server for f, writing into a MemorySink.
func (l *fakeLink) bind(f *Flusher) *MemorySink {
	l.f, l.sink = f, &MemorySink{}
	l.ing = NewIngestor(l.sink, nil)
	return l.sink
}

func (l *fakeLink) send(ctx context.Context, env channel.Envelope) error {
	l.mu.Lock()
	if !l.up {
		l.mu.Unlock()
		return channel.ErrNotConnected
	}
	l.envs = append(l.envs, env)
	f, ing := l.f, l.ing
	l.mu.Unlock()
	if f != nil && env.Type == channel.TypeMonData {
		if ack, _ := ing.Process(ctx, "mon-a", env); ack != nil {
			f.HandleAck(*ack)
		}
	}
	return nil
}

func (l *fakeLink) setUp(up bool) {
	l.mu.Lock()
	l.up = up
	l.mu.Unlock()
}

func (l *fakeLink) received() []channel.Envelope {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]channel.Envelope(nil), l.envs...)
}

func result(target string, i int) probe.Result {
	return probe.Result{TargetID: target, Type: probe.TypeTCP, Time: time.Unix(1_700_000_000+int64(i), 0).UTC(), OK: true, Latency: time.Duration(i) * time.Millisecond}
}

func TestBacklogFlushesOnReconnectInOrder(t *testing.T) {
	link := &fakeLink{}
	f := NewFlusher(link.send, FlusherOptions{MaxBatch: 4})
	sink := link.bind(f)
	for i := range 10 {
		f.Add(result("mj-0001/tcp", i))
	}
	// Channel down: flush fails, nothing lost, nothing sent.
	if err := f.Flush(context.Background()); !errors.Is(err, channel.ErrNotConnected) {
		t.Fatalf("flush while down = %v", err)
	}
	if f.Pending() != 10 || len(link.received()) != 0 {
		t.Fatalf("pending = %d, sent = %d", f.Pending(), len(link.received()))
	}
	// More results arrive during the outage.
	f.Add(result("mj-0001/tcp", 10))
	f.Add(result("mj-0001/tcp", 11))

	// Reconnect: the whole backlog goes out, oldest first, in batches (formed batches are immutable so re-sends are identical).
	link.setUp(true)
	if err := f.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f.Pending() != 0 {
		t.Errorf("pending after flush = %d", f.Pending())
	}
	envs := link.received()
	if len(envs) != 4 {
		t.Fatalf("%d envelopes, want 4 (batches formed at the first flush stay 4+4+2, then 2 more)", len(envs))
	}
	for _, env := range envs {
		if env.Type != channel.TypeMonData {
			t.Errorf("envelope type %q", env.Type)
		}
	}
	got := sink.Samples()
	if len(got) != 12 {
		t.Fatalf("sink has %d samples, want 12", len(got))
	}
	for i, s := range got {
		if s.Result.Latency != time.Duration(i)*time.Millisecond || s.Agent != "mon-a" {
			t.Errorf("sample %d out of order or mislabelled: %+v", i, s)
		}
	}
}

func TestFlusherMemoryCeilingStallsInsteadOfDroppingSilently(t *testing.T) {
	link := &fakeLink{}
	var states []State
	f := NewFlusher(link.send, FlusherOptions{MaxBuffered: 5, Now: func() time.Time { return time.Unix(1_700_000_000, 0) }, OnState: func(st State) { states = append(states, st) }})
	sink := link.bind(f)
	for i := range 8 {
		f.Add(result("t", i))
	}
	// The ceiling raises a stall at the next flush; nothing is dropped.
	if err := f.Flush(context.Background()); !errors.Is(err, channel.ErrNotConnected) {
		t.Fatalf("flush while down = %v", err)
	}
	if f.Pending() != 8 || f.Dropped() != 0 {
		t.Errorf("pending/dropped = %d/%d, want 8/0 (never dropped silently)", f.Pending(), f.Dropped())
	}
	if len(states) != 1 || !states[0].Stalled {
		t.Fatalf("states = %+v, want one stalled", states)
	}
	// Once the server is back the whole backlog is delivered and the stall clears.
	link.setUp(true)
	if err := f.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := sink.Samples(); len(got) != 8 || got[0].Result.Latency != 0 {
		t.Errorf("samples = %d, want all 8 oldest first", len(got))
	}
	if len(states) != 2 || states[1].Stalled || f.Stalled().Stalled {
		t.Errorf("states after recovery = %+v", states)
	}
}

func TestFlushIntervalDefaultsToOneSecondAndClampsToOneToThreeSeconds(t *testing.T) {
	for in, want := range map[time.Duration]time.Duration{
		-time.Second:            time.Second,
		0:                       time.Second,
		100 * time.Millisecond:  time.Second,
		999 * time.Millisecond:  time.Second,
		time.Second:             time.Second,
		1500 * time.Millisecond: 1500 * time.Millisecond,
		2200 * time.Millisecond: 2200 * time.Millisecond,
		3 * time.Second:         3 * time.Second,
		10 * time.Second:        3 * time.Second,
	} {
		if got := NewFlusher(nil, FlusherOptions{Interval: in}).Interval(); got != want {
			t.Errorf("interval(%v) = %v, want %v", in, got, want)
		}
	}
	if DefaultFlushInterval != time.Second || MinFlushInterval != time.Second || MaxFlushInterval != 3*time.Second {
		t.Errorf("flush default/min/max = %v/%v/%v, want 1s/1s/3s", DefaultFlushInterval, MinFlushInterval, MaxFlushInterval)
	}
}

func TestFlusherRunFlushesPeriodicallyAndRecovers(t *testing.T) {
	if testing.Short() {
		t.Skip("takes a few seconds")
	}
	link := &fakeLink{}
	f := NewFlusher(link.send, FlusherOptions{Interval: MinFlushInterval})
	link.bind(f)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { f.Run(ctx); close(done) }()

	f.Add(result("t", 1))
	time.Sleep(MinFlushInterval + 500*time.Millisecond)
	if len(link.received()) != 0 || f.Pending() != 1 {
		t.Fatalf("link down: sent %d, pending %d", len(link.received()), f.Pending())
	}
	link.setUp(true)
	deadline := time.Now().Add(MinFlushInterval + 2*time.Second)
	for f.Pending() != 0 && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if f.Pending() != 0 || len(link.received()) != 1 {
		t.Errorf("after reconnect: pending %d, sent %d", f.Pending(), len(link.received()))
	}
	cancel()
	<-done
}

func TestIngestLabelsHistoryAndIgnoresOtherTypes(t *testing.T) {
	j, _ := openJobs(t)
	job, err := j.Create(Spec{IP: "10.0.0.1", Origin: "https://a.example.com"}, []string{"mon-a"})
	if err != nil {
		t.Fatal(err)
	}
	sink := &MemorySink{}
	ing := NewIngestor(sink, j.HistoryKeyFor)

	env, err := channel.NewEnvelope(channel.TypeMonData, "mon-1", Batch{Seq: 1, Results: []probe.Result{
		result(job.ID+"/tcp", 1),
		result("unknown-target", 2),
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := ing.Handle(context.Background(), "mon-a", env); err != nil {
		t.Fatal(err)
	}
	got := sink.Samples()
	if len(got) != 2 || got[0].HistoryKey != job.HistoryKey || got[1].HistoryKey != "" {
		t.Errorf("samples = %+v", got)
	}

	if err := ing.Handle(context.Background(), "mon-a", channel.Envelope{Type: channel.TypeEvManifest}); err != nil {
		t.Errorf("evidence envelope must be ignored by the monitor path: %v", err)
	}
	if err := ing.Handle(context.Background(), "", env); err == nil {
		t.Error("mon-data from an unidentified peer accepted")
	}
	if err := ing.Handle(context.Background(), "mon-a", channel.Envelope{Type: channel.TypeMonData, Payload: []byte("{bad")}); err == nil {
		t.Error("garbage payload accepted")
	}
	if len(sink.Samples()) != 2 {
		t.Error("rejected envelopes wrote samples")
	}
}

func TestConfigEnvelopeRoundTrip(t *testing.T) {
	j, _ := openJobs(t)
	if _, err := j.Create(Spec{IP: "10.0.0.1", Origin: "https://a.example.com"}, []string{"mon-a"}); err != nil {
		t.Fatal(err)
	}
	want := j.ConfigFor("mon-a")
	env, err := ConfigEnvelope(want)
	if err != nil {
		t.Fatal(err)
	}
	if env.Type != channel.TypeMonConfig {
		t.Errorf("type = %q", env.Type)
	}
	got, err := DecodeConfig(env)
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprintf("%+v", got) != fmt.Sprintf("%+v", want) {
		t.Errorf("config changed on the wire:\n got %+v\nwant %+v", got, want)
	}
	if _, err := DecodeConfig(channel.Envelope{Type: channel.TypeMonData}); err == nil {
		t.Error("wrong type decoded")
	}
}

func TestUpdateJobInPlaceAndOverrideRemapping(t *testing.T) {
	j, dir := openJobs(t)
	created, err := j.Create(Spec{
		IP:         "10.0.0.1",
		Origin:     "https://app.example.com",
		Paths:      []string{"/a", "/b"},
		ProbeTypes: []probe.Type{probe.TypeICMP, probe.TypeTCP, probe.TypeHTTP},
	}, []string{"mon-a", "mon-b"})
	if err != nil {
		t.Fatal(err)
	}
	origin := created.Origin
	wantKey := created.HistoryKey

	// Override icmp (1500ms) and /b (2500ms); leave /a and tcp at default (0).
	if err := j.SetTargetInterval(created.ID, created.ID+"/icmp", 1500*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if err := j.SetTargetInterval(created.ID, created.ID+"/http/1", 2500*time.Millisecond); err != nil {
		t.Fatal(err)
	}

	updated, diff, err := j.Update(created.ID, Spec{
		IP:         "10.0.0.1",
		Origin:     "https://app.example.com",
		Paths:      []string{"/b", "/c"},
		ProbeTypes: []probe.Type{probe.TypeICMP, probe.TypeHTTP, probe.TypeDNS},
	}, []string{"mon-b", "mon-c"})
	if err != nil {
		t.Fatalf("Update = %v", err)
	}
	if updated.ID != created.ID || !updated.CreatedAt.Equal(created.CreatedAt) {
		t.Errorf("identity changed: got (%s, %v), want (%s, %v)", updated.ID, updated.CreatedAt, created.ID, created.CreatedAt)
	}
	if updated.HistoryKey != wantKey || updated.IP != created.IP || updated.Origin != created.Origin ||
		updated.DNSName != created.DNSName || updated.DNSServer != created.DNSServer {
		t.Errorf("target identity changed: %+v, want it unchanged from %+v", updated, created)
	}
	if hk, ok := j.HistoryKeyFor(updated.ID + "/icmp"); !ok || hk != wantKey {
		t.Errorf("HistoryKeyFor = (%q, %v), want (%q, true)", hk, ok, wantKey)
	}
	if fmt.Sprint(diff.Added) != "[mon-c]" || fmt.Sprint(diff.Kept) != "[mon-b]" || fmt.Sprint(diff.Removed) != "[mon-a]" {
		t.Errorf("diff = %+v, want Added=[mon-c] Kept=[mon-b] Removed=[mon-a]", diff)
	}

	// ConfigFor: removed agent gets empty targets; kept and added agents get new targets.
	if cfgA := j.ConfigFor("mon-a"); len(cfgA.Targets) != 0 {
		t.Errorf("removed mon-a targets = %+v, want empty", cfgA.Targets)
	}
	for _, id := range []string{"mon-b", "mon-c"} {
		cfg := j.ConfigFor(id)
		if len(cfg.Targets) != 4 {
			t.Fatalf("%s targets = %d (%+v), want 4", id, len(cfg.Targets), cfg.Targets)
		}
		byAddr := map[string]probe.Target{}
		for _, tgt := range cfg.Targets {
			byAddr[tgt.Address] = tgt
		}
		if byAddr["10.0.0.1"].IntervalMS != 1500 {
			t.Errorf("%s icmp IntervalMS = %d, want 1500", id, byAddr["10.0.0.1"].IntervalMS)
		}
		if byAddr[origin+"/b"].IntervalMS != 2500 {
			t.Errorf("%s /b IntervalMS = %d, want 2500 (shifted from /http/1 to /http/0)", id, byAddr[origin+"/b"].IntervalMS)
		}
		if byAddr[origin+"/c"].IntervalMS != 0 {
			t.Errorf("%s /c IntervalMS = %d, want 0", id, byAddr[origin+"/c"].IntervalMS)
		}
		if byAddr["app.example.com"].IntervalMS != 0 || byAddr["app.example.com"].Type != probe.TypeDNS {
			t.Errorf("%s dns target = %+v", id, byAddr["app.example.com"])
		}
	}

	// History stays under the same key: created then updated; disk round-trip matches.
	evs := j.History("10.0.0.1", "https://app.example.com")
	if len(evs) != 2 || evs[0].Kind != "created" || evs[1].Kind != "updated" {
		t.Errorf("history = %+v, want created then updated", evs)
	}
	re, err := OpenJobs(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := re.Get(created.ID); !ok || got.HistoryKey != wantKey || len(got.Targets) != 8 {
		t.Errorf("reloaded = %+v (ok=%v)", got, ok)
	}

	// Uniform override across all existing targets propagates to newly added targets.
	for _, tgtID := range []string{created.ID + "/icmp", created.ID + "/http/0", created.ID + "/http/1", created.ID + "/dns"} {
		if err := j.SetTargetInterval(created.ID, tgtID, 2000*time.Millisecond); err != nil {
			t.Fatalf("SetTargetInterval(%s): %v", tgtID, err)
		}
	}
	uniformUp, _, err := j.Update(created.ID, Spec{
		IP:         "10.0.0.1",
		Origin:     "https://app.example.com",
		Paths:      []string{"/b", "/c", "/d"},
		ProbeTypes: []probe.Type{probe.TypeICMP, probe.TypeTCP, probe.TypeHTTP},
	}, []string{"mon-b"})
	if err != nil {
		t.Fatal(err)
	}
	if uniformUp.HistoryKey != wantKey {
		t.Errorf("HistoryKey after second update = %q, want %q", uniformUp.HistoryKey, wantKey)
	}
	for _, at := range uniformUp.Targets {
		if at.Target.IntervalMS != 2000 {
			t.Errorf("uniform override not inherited by %+v", at.Target)
		}
	}
}

func TestUpdateJobRejectsTargetChange(t *testing.T) {
	j, _ := openJobs(t)
	created, err := j.Create(Spec{
		IP:         "10.0.0.1",
		Origin:     "https://app.example.com",
		ProbeTypes: []probe.Type{probe.TypeICMP, probe.TypeHTTP},
	}, []string{"mon-a"})
	if err != nil {
		t.Fatal(err)
	}
	base := Spec{IP: "10.0.0.1", Origin: "https://app.example.com", ProbeTypes: []probe.Type{probe.TypeICMP, probe.TypeHTTP}}
	for name, mutate := range map[string]func(*Spec){
		"ip":         func(s *Spec) { s.IP = "10.0.0.2" },
		"origin":     func(s *Spec) { s.Origin = "https://other.example.com" },
		"dns name":   func(s *Spec) { s.DNSName = "other.example.com" },
		"dns server": func(s *Spec) { s.DNSServer = "198.51.100.53" },
	} {
		spec := base
		mutate(&spec)
		if _, _, err := j.Update(created.ID, spec, []string{"mon-a"}); !errors.Is(err, ErrTargetImmutable) {
			t.Errorf("%s change: err = %v, want ErrTargetImmutable", name, err)
		}
	}
	after, _ := j.Get(created.ID)
	if after.HistoryKey != created.HistoryKey || after.IP != created.IP || after.Origin != created.Origin ||
		len(after.Targets) != len(created.Targets) {
		t.Errorf("rejected updates mutated job: %+v", after)
	}
	if evs := j.History("10.0.0.1", "https://app.example.com"); len(evs) != 1 {
		t.Errorf("rejected updates wrote history: %+v", evs)
	}
}

func TestUpdateJobValidationAndNotFound(t *testing.T) {
	j, _ := openJobs(t)
	created, err := j.Create(Spec{IP: "10.0.0.1", Origin: "https://app.example.com"}, []string{"mon-a"})
	if err != nil {
		t.Fatal(err)
	}

	if _, _, err := j.Update("mj-9999", Spec{IP: "10.0.0.2"}, []string{"mon-a"}); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown id: %v, want ErrNotFound", err)
	}
	for _, tc := range []struct {
		spec   Spec
		agents []string
		want   error
	}{
		{Spec{IP: ""}, []string{"mon-a"}, ErrIPRequired},
		{Spec{IP: "bad"}, []string{"mon-a"}, ErrBadIP},
		{Spec{IP: "10.0.0.1", Origin: "ftp://bad"}, []string{"mon-a"}, ErrBadOrigin},
		{Spec{IP: "10.0.0.1", Paths: []string{"/x"}}, []string{"mon-a"}, ErrPathNeedsOrg},
		{Spec{IP: "10.0.0.1", Origin: "https://app.example.com", Paths: []string{"bad"}}, []string{"mon-a"}, ErrBadPath},
		{Spec{IP: "10.0.0.1", ProbeTypes: []probe.Type{"bogus"}}, []string{"mon-a"}, ErrBadProbeType},
		{Spec{IP: "10.0.0.1", ProbeTypes: []probe.Type{probe.TypeTCP}}, []string{"mon-a"}, ErrOriginRequired},
		{Spec{IP: "10.0.0.1", ProbeTypes: []probe.Type{probe.TypeDNS}}, []string{"mon-a"}, ErrDNSNameRequired},
		{Spec{IP: "10.0.0.1"}, nil, ErrNoMonitorAgent},
	} {
		if _, _, err := j.Update(created.ID, tc.spec, tc.agents); !errors.Is(err, tc.want) {
			t.Errorf("Update(%+v, %v) = %v, want %v", tc.spec, tc.agents, err, tc.want)
		}
	}
	after, _ := j.Get(created.ID)
	if after.HistoryKey != created.HistoryKey || len(after.Targets) != len(created.Targets) {
		t.Errorf("failed updates mutated job: %+v", after)
	}
}
