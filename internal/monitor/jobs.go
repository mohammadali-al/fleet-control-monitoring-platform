package monitor

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/config"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/probe"
)

// JobsFileName is the jobs file inside <DataDir>/monitor/ (D-0006).
const JobsFileName = "jobs.json"

const jobsFormatVersion = 1

// Errors returned by Jobs.
var (
	ErrIPRequired      = errors.New("monitor: ip is required")
	ErrBadIP           = errors.New("monitor: invalid ip")
	ErrBadOrigin       = errors.New("monitor: invalid origin (want scheme://host:port)")
	ErrBadPath         = errors.New("monitor: invalid path (want a path starting with /)")
	ErrPathNeedsOrg    = errors.New("monitor: paths need an origin")
	ErrBadProbeType    = errors.New("monitor: invalid probe type (want icmp, tcp, http or dns)")
	ErrOriginRequired  = errors.New("monitor: tcp and http probes require an origin")
	ErrDNSNameRequired = errors.New("monitor: dns probe requires a query name or origin")
	ErrBadDNSServer    = errors.New("monitor: invalid dns server (want host or host:port)")
	ErrDuplicate       = errors.New("monitor: a job for this (ip, origin) already exists")
	ErrNotFound        = errors.New("monitor: no such job")
	// ErrTargetImmutable rejects an edit that tries to change a job's target
	// identity (ip, origin, dns name or dns server); delete and re-create instead.
	ErrTargetImmutable = errors.New("monitor: a job's target (ip, origin, dns) cannot be changed; delete the job and create a new one")
	ErrNoMonitorAgent  = errors.New("monitor: no monitor agents available")
	// ErrMonitorActive is returned by Create while any monitor job exists: only
	// one monitor job may be active system-wide (mirrors the single active-test
	// lock). Use errors.As with *ActiveJobError to learn which job holds it.
	ErrMonitorActive = errors.New("monitor: a monitor job is already active")

	// Deprecated: no longer returned. Kept declared because internal/panel
	// still maps them to HTTP 409; the single-job lock replaced both.
	ErrNoCapacity = errors.New("monitor: job exceeds the maximum number of targets")
	ErrAgentBusy  = errors.New("monitor: that monitor agent already runs a job")
)

// ActiveJobError reports that Create was refused because another job holds the
// system-wide single-active-job lock. It unwraps to ErrMonitorActive.
type ActiveJobError struct {
	Active Job
}

func (e *ActiveJobError) Error() string {
	label := e.Active.Origin
	if label == "" {
		label = e.Active.IP
	}
	return fmt.Sprintf("%s: %s (%s); delete it before creating another", ErrMonitorActive, e.Active.ID, label)
}

func (e *ActiveJobError) Unwrap() error { return ErrMonitorActive }

// Spec is what a caller supplies to create a job.
type Spec struct {
	// IP is required: the address the target machine answers on.
	IP string
	// Origin is optional: scheme://host:port. Default ports (80/443) are
	// filled in, so http://h and http://h:80 are the same origin.
	Origin string
	// Paths are the paths of the origin to probe over HTTP (default "/").
	// Only valid with an Origin.
	Paths []string
	// ProbeTypes chooses which probe types to create (icmp, tcp, http, dns).
	// When empty, defaults to ICMP (plus TCP and HTTP when Origin is set).
	ProbeTypes []probe.Type
	// DNSName is the query name for DNS targets (defaults to Origin's host).
	DNSName string
	// DNSServer is an optional resolver (host or host:port) for DNS targets;
	// empty uses the system resolver.
	DNSServer string
}

// SpecFromURL builds a Spec from the form the operator enters: an IP and a
// URL, from which the origin and path are derived.
func SpecFromURL(ip, rawURL string) (Spec, error) {
	if strings.TrimSpace(rawURL) == "" {
		return Spec{IP: ip}, nil
	}
	origin, path, err := SplitURL(rawURL)
	if err != nil {
		return Spec{}, err
	}
	return Spec{IP: ip, Origin: origin, Paths: []string{path}}, nil
}

// SplitURL derives the normalised origin and the request path (with query)
// from a URL.
func SplitURL(raw string) (origin, path string, err error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", "", fmt.Errorf("%w: %v", ErrBadOrigin, err)
	}
	origin, err = originOf(u)
	if err != nil {
		return "", "", err
	}
	path = u.RequestURI()
	if path == "*" || path == "" {
		path = "/"
	}
	return origin, path, nil
}

// NormalizeOrigin validates an origin (scheme://host[:port], no path) and
// returns its canonical form with the port always present.
func NormalizeOrigin(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrBadOrigin, err)
	}
	if (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("%w: %q has a path, query or fragment", ErrBadOrigin, raw)
	}
	return originOf(u)
}

func originOf(u *url.URL) (string, error) {
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", fmt.Errorf("%w: scheme must be http or https", ErrBadOrigin)
	}
	host := strings.ToLower(u.Hostname())
	if host == "" || u.User != nil {
		return "", fmt.Errorf("%w: missing host", ErrBadOrigin)
	}
	port := u.Port()
	if port == "" {
		port = map[string]string{"http": "80", "https": "443"}[scheme]
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
		return "", fmt.Errorf("%w: bad port %q", ErrBadOrigin, port)
	}
	return scheme + "://" + net.JoinHostPort(host, port), nil
}

func normalizePath(p string) (string, error) {
	if !strings.HasPrefix(p, "/") || strings.ContainsAny(p, " \t\r\n") {
		return "", fmt.Errorf("%w: %q", ErrBadPath, p)
	}
	return p, nil
}

// Event is one entry in a (ip, origin) history.
type Event struct {
	Time   time.Time `json:"time"`
	Kind   string    `json:"kind"` // created, path-added, deleted
	Job    string    `json:"job,omitempty"`
	Detail string    `json:"detail,omitempty"`
}

// AssignedTarget is a probe target together with the monitor agent that runs it.
type AssignedTarget struct {
	Agent  string       `json:"agent"`
	Target probe.Target `json:"target"`
}

// Job is a stateful monitor job. It is bound to a target identity, not to the
// duration of any test: it lives until deleted.
type Job struct {
	ID string `json:"id"`
	IP string `json:"ip"`
	// Origin is the canonical scheme://host:port, or empty.
	Origin string `json:"origin,omitempty"`
	// Paths are the origin paths probed over HTTP.
	Paths []string `json:"paths,omitempty"`
	// ProbeTypes are the explicitly selected probe types, if any.
	ProbeTypes []probe.Type `json:"probe_types,omitempty"`
	// DNSName is the DNS query name when DNS probing is configured.
	DNSName string `json:"dns_name,omitempty"`
	// DNSServer is the optional DNS resolver (host:port).
	DNSServer string `json:"dns_server,omitempty"`
	// HistoryKey is the unique (ip, origin) history this job feeds.
	HistoryKey string `json:"history_key"`
	// Agents are the monitor agents that run this job, in selection order. Each
	// probes the same single target with the same probe types.
	Agents []string `json:"agents"`
	// Targets is the (agent x target) expansion: every target once per agent.
	Targets   []AssignedTarget `json:"targets"`
	CreatedAt time.Time        `json:"created_at"`
}

// HistoryKey is the platform-wide unique history identity of (ip, origin).
func HistoryKey(ip, origin string) string { return ip + "|" + origin }

// Settings are the server-wide probe settings pushed to every monitor agent.
type Settings struct {
	IntervalMS int                `json:"interval_ms"`
	TimeoutMS  map[probe.Type]int `json:"timeout_ms"`
}

// DefaultSettings returns the initial settings: the documented fallbacks, now
// owned by the server.
func DefaultSettings() Settings {
	return Settings{
		IntervalMS: int(probe.FallbackInterval / time.Millisecond),
		TimeoutMS: map[probe.Type]int{
			probe.TypeHTTP: int(probe.FallbackHTTPTimeout / time.Millisecond),
			probe.TypeTCP:  int(probe.FallbackTCPTimeout / time.Millisecond),
			probe.TypeICMP: int(probe.FallbackICMPTimeout / time.Millisecond),
			probe.TypeDNS:  int(probe.FallbackDNSTimeout / time.Millisecond),
		},
	}
}

type jobsFile struct {
	Version   int                `json:"version"`
	NextSeq   int                `json:"next_seq"`
	Settings  Settings           `json:"settings"`
	Jobs      []Job              `json:"jobs"`
	Histories map[string][]Event `json:"histories,omitempty"`
}

// Jobs is the server's set of monitor jobs, persisted under
// <DataDir>/monitor/jobs.json (D-0006). All methods are safe for concurrent
// use; every change is written to disk before it takes effect.
type Jobs struct {
	dir string
	now func() time.Time

	mu        sync.Mutex
	seq       int
	settings  Settings
	byID      map[string]*Job
	histories map[string][]Event
	onCommit  func()
}

// OnCommit installs a notification for successfully persisted Jobs changes.
// The callback runs under the Jobs lock and must not read Jobs.
func (j *Jobs) OnCommit(notify func()) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.onCommit = notify
}

// OpenJobs loads the jobs under dataDir, or starts empty if there is no file.
func OpenJobs(dataDir string) (*Jobs, error) {
	j := &Jobs{
		dir:       filepath.Join(dataDir, config.MonitorDirName),
		now:       time.Now,
		seq:       1,
		settings:  DefaultSettings(),
		byID:      map[string]*Job{},
		histories: map[string][]Event{},
	}
	data, err := os.ReadFile(j.path())
	if errors.Is(err, fs.ErrNotExist) {
		return j, nil
	}
	if err != nil {
		return nil, fmt.Errorf("monitor: read %s: %w", j.path(), err)
	}
	var f jobsFile
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("monitor: parse %s: %w", j.path(), err)
	}
	if f.Version != jobsFormatVersion {
		return nil, fmt.Errorf("monitor: %s has unsupported version %d", j.path(), f.Version)
	}
	keys := map[string]string{}
	for i := range f.Jobs {
		job := f.Jobs[i]
		if job.ID == "" || job.IP == "" {
			return nil, fmt.Errorf("monitor: %s: job %d has no id or ip", j.path(), i)
		}
		if _, dup := j.byID[job.ID]; dup {
			return nil, fmt.Errorf("monitor: %s: duplicate job id %q", j.path(), job.ID)
		}
		if other, dup := keys[job.HistoryKey]; dup {
			return nil, fmt.Errorf("monitor: %s: jobs %q and %q share (ip, origin) %q", j.path(), other, job.ID, job.HistoryKey)
		}
		keys[job.HistoryKey] = job.ID
		if len(job.Agents) == 0 {
			job.Agents = agentsOf(job.Targets)
		}
		j.byID[job.ID] = &job
	}
	j.seq = max(f.NextSeq, 1)
	if f.Settings.IntervalMS > 0 {
		j.settings = f.Settings
	}
	if f.Histories != nil {
		j.histories = f.Histories
	}
	return j, nil
}

// Dir is the monitor directory; Path the jobs file.
func (j *Jobs) Dir() string  { return j.dir }
func (j *Jobs) path() string { return filepath.Join(j.dir, JobsFileName) }

// AgentDiff summarizes which monitor agents were added, kept, or removed by an
// in-place job update.
type AgentDiff struct {
	Added   []string
	Kept    []string
	Removed []string
}

type normalizedJobSpec struct {
	ip         string
	origin     string
	paths      []string
	probeTypes []probe.Type
	dnsName    string
	dnsServer  string
	historyKey string
	agents     []string
}

func normalizeJobSpec(spec Spec, agentIDs []string) (normalizedJobSpec, error) {
	ip := strings.TrimSpace(spec.IP)
	if ip == "" {
		return normalizedJobSpec{}, ErrIPRequired
	}
	addr, err := netip.ParseAddr(ip)
	if err != nil {
		return normalizedJobSpec{}, fmt.Errorf("%w: %q", ErrBadIP, ip)
	}
	ip = addr.Unmap().String()

	origin := ""
	if strings.TrimSpace(spec.Origin) != "" {
		if origin, err = NormalizeOrigin(spec.Origin); err != nil {
			return normalizedJobSpec{}, err
		}
	}
	probeTypes, err := normalizeProbeTypes(spec.ProbeTypes)
	if err != nil {
		return normalizedJobSpec{}, err
	}
	wantHTTP := len(probeTypes) == 0 || slices.Contains(probeTypes, probe.TypeHTTP)
	wantTCP := slices.Contains(probeTypes, probe.TypeTCP)
	wantDNS := slices.Contains(probeTypes, probe.TypeDNS)
	if (wantTCP || (len(probeTypes) > 0 && wantHTTP)) && origin == "" {
		return normalizedJobSpec{}, ErrOriginRequired
	}
	var paths []string
	for _, p := range spec.Paths {
		if origin == "" {
			return normalizedJobSpec{}, ErrPathNeedsOrg
		}
		if p, err = normalizePath(p); err != nil {
			return normalizedJobSpec{}, err
		}
		if !slices.Contains(paths, p) {
			paths = append(paths, p)
		}
	}
	if origin != "" && len(paths) == 0 && wantHTTP {
		paths = []string{"/"}
	}
	dnsName, dnsServer, err := normalizeDNSSpec(spec.DNSName, spec.DNSServer, origin, wantDNS)
	if err != nil {
		return normalizedJobSpec{}, err
	}
	var agents []string
	for _, a := range agentIDs {
		if a = strings.TrimSpace(a); a != "" && !slices.Contains(agents, a) {
			agents = append(agents, a)
		}
	}
	if len(agents) == 0 {
		return normalizedJobSpec{}, ErrNoMonitorAgent
	}
	keyOrigin := origin
	if keyOrigin == "" && dnsName != "" {
		keyOrigin = "dns://" + dnsName
	}
	return normalizedJobSpec{
		ip:         ip,
		origin:     origin,
		paths:      paths,
		probeTypes: probeTypes,
		dnsName:    dnsName,
		dnsServer:  dnsServer,
		historyKey: HistoryKey(ip, keyOrigin),
		agents:     agents,
	}, nil
}

// Create makes a job from spec and assigns its targets to every agent in
// agentIDs: each agent independently probes the same single target. Only one
// job may exist at a time (system-wide). It fails, changing nothing, if ip is
// missing or invalid, the origin or a path is malformed, agentIDs is empty, or
// a job already exists (*ActiveJobError, which unwraps to ErrMonitorActive).
func (j *Jobs) Create(spec Spec, agentIDs []string) (Job, error) {
	n, err := normalizeJobSpec(spec, agentIDs)
	if err != nil {
		return Job{}, err
	}

	j.mu.Lock()
	defer j.mu.Unlock()
	if active, ok := j.activeLocked(); ok {
		return Job{}, &ActiveJobError{Active: *cloneJob(&active)}
	}
	job := Job{
		ID:         fmt.Sprintf("mj-%04d", j.seq),
		IP:         n.ip,
		Origin:     n.origin,
		Paths:      n.paths,
		ProbeTypes: n.probeTypes,
		DNSName:    n.dnsName,
		DNSServer:  n.dnsServer,
		HistoryKey: n.historyKey,
		Agents:     n.agents,
		CreatedAt:  j.now().UTC(),
	}
	targets := initialTargets(job)
	for _, a := range n.agents {
		for _, t := range targets {
			job.Targets = append(job.Targets, AssignedTarget{Agent: a, Target: t})
		}
	}
	stored := job
	if err := j.commitLocked(func() {
		j.seq++
		j.byID[stored.ID] = &stored
		j.histories[n.historyKey] = append(j.histories[n.historyKey], Event{Time: stored.CreatedAt, Kind: "created", Job: stored.ID})
	}); err != nil {
		return Job{}, err
	}
	return *cloneJob(&job), nil
}

// Update applies spec and agentIDs to an existing job in place, preserving its
// ID, CreatedAt and target identity (IP, Origin, DNSName, DNSServer, HistoryKey),
// recomputing Targets from the new paths, probe types and agents, remapping
// per-target frequency overrides, and returning the added/kept/removed agent
// diff. A spec whose target identity differs from the job's fails with
// ErrTargetImmutable and changes nothing.
func (j *Jobs) Update(id string, spec Spec, agentIDs []string) (Job, AgentDiff, error) {
	n, err := normalizeJobSpec(spec, agentIDs)
	if err != nil {
		return Job{}, AgentDiff{}, err
	}

	j.mu.Lock()
	defer j.mu.Unlock()
	existing, ok := j.byID[id]
	if !ok {
		return Job{}, AgentDiff{}, ErrNotFound
	}
	if n.ip != existing.IP || n.origin != existing.Origin ||
		n.dnsServer != existing.DNSServer ||
		effectiveDNSName(n.dnsName, n.origin) != effectiveDNSName(existing.DNSName, existing.Origin) {
		return Job{}, AgentDiff{}, ErrTargetImmutable
	}

	beforeAgents := existing.Agents
	if len(beforeAgents) == 0 {
		beforeAgents = agentsOf(existing.Targets)
	}
	diff := diffAgents(beforeAgents, n.agents)
	ivSnap := snapshotTargetIntervals(*existing)

	updated := Job{
		ID:         existing.ID,
		IP:         existing.IP,
		Origin:     existing.Origin,
		Paths:      n.paths,
		ProbeTypes: n.probeTypes,
		DNSName:    existing.DNSName,
		DNSServer:  existing.DNSServer,
		HistoryKey: existing.HistoryKey,
		Agents:     n.agents,
		CreatedAt:  existing.CreatedAt,
	}
	targets := initialTargets(updated)
	applyIntervalSnapshot(targets, updated.Origin, ivSnap)
	for _, a := range n.agents {
		for _, t := range targets {
			updated.Targets = append(updated.Targets, AssignedTarget{Agent: a, Target: t})
		}
	}

	now := j.now().UTC()
	detail := updateEventDetail(*existing, updated, diff)
	stored := updated
	if err := j.commitLocked(func() {
		j.byID[id] = &stored
		j.histories[updated.HistoryKey] = append(j.histories[updated.HistoryKey], Event{
			Time:   now,
			Kind:   "updated",
			Job:    updated.ID,
			Detail: detail,
		})
	}); err != nil {
		return Job{}, AgentDiff{}, err
	}
	return *cloneJob(&updated), diff, nil
}

// effectiveDNSName is the query name a dns probe would use: the explicit name,
// else the origin's host. It lets a job edit that toggles the dns probe type
// (which only derives the name from the origin when required) compare equal.
func effectiveDNSName(name, origin string) string {
	if name != "" || origin == "" {
		return name
	}
	u, err := url.Parse(origin)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

func diffAgents(before, after []string) AgentDiff {
	var diff AgentDiff
	for _, a := range after {
		if slices.Contains(before, a) {
			diff.Kept = append(diff.Kept, a)
		} else {
			diff.Added = append(diff.Added, a)
		}
	}
	for _, a := range before {
		if !slices.Contains(after, a) {
			diff.Removed = append(diff.Removed, a)
		}
	}
	return diff
}

type intervalSnapshot struct {
	byID       map[string]int
	byHTTPPath map[string]int
	oldPaths   map[string]bool
	uniformMS  int
}

func snapshotTargetIntervals(existing Job) intervalSnapshot {
	snap := intervalSnapshot{
		byID:       map[string]int{},
		byHTTPPath: map[string]int{},
		oldPaths:   map[string]bool{},
	}
	if len(existing.Targets) == 0 {
		return snap
	}
	uniform := existing.Targets[0].Target.IntervalMS
	allSame := uniform > 0
	for _, at := range existing.Targets {
		t := at.Target
		if t.IntervalMS != uniform {
			allSame = false
		}
		if t.Type == probe.TypeHTTP && existing.Origin != "" {
			if p := strings.TrimPrefix(t.Address, existing.Origin); p != t.Address {
				snap.oldPaths[p] = true
				if t.IntervalMS > 0 {
					snap.byHTTPPath[p] = t.IntervalMS
				}
				continue
			}
		}
		if t.IntervalMS > 0 {
			snap.byID[t.ID] = t.IntervalMS
		}
	}
	if allSame {
		snap.uniformMS = uniform
	}
	return snap
}

func applyIntervalSnapshot(targets []probe.Target, origin string, snap intervalSnapshot) {
	for i := range targets {
		t := &targets[i]
		if t.Type == probe.TypeHTTP && origin != "" {
			p := strings.TrimPrefix(t.Address, origin)
			if ms := snap.byHTTPPath[p]; ms > 0 {
				t.IntervalMS = ms
				continue
			}
			if !snap.oldPaths[p] && snap.uniformMS > 0 {
				t.IntervalMS = snap.uniformMS
			}
			continue
		}
		if ms := snap.byID[t.ID]; ms > 0 {
			t.IntervalMS = ms
		} else if snap.uniformMS > 0 {
			t.IntervalMS = snap.uniformMS
		}
	}
}

func updateEventDetail(before, after Job, diff AgentDiff) string {
	var parts []string
	if len(diff.Added) > 0 {
		parts = append(parts, "added="+strings.Join(diff.Added, ","))
	}
	if len(diff.Removed) > 0 {
		parts = append(parts, "removed="+strings.Join(diff.Removed, ","))
	}
	if len(parts) == 0 {
		parts = append(parts, fmt.Sprintf("targets=%d agents=%s", len(after.Targets), strings.Join(after.Agents, ",")))
	}
	return strings.Join(parts, " ")
}

// AddPath adds another path of the job's origin (several paths of one origin
// are allowed under the one job) on every monitor agent of the job.
func (j *Jobs) AddPath(id, path string) (Job, error) {
	path, err := normalizePath(path)
	if err != nil {
		return Job{}, err
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	job, ok := j.byID[id]
	if !ok {
		return Job{}, ErrNotFound
	}
	if job.Origin == "" {
		return Job{}, ErrPathNeedsOrg
	}
	if slices.Contains(job.Paths, path) {
		return *cloneJob(job), nil
	}
	agents := job.Agents
	if len(agents) == 0 {
		agents = agentsOf(job.Targets)
	}
	if len(agents) == 0 {
		return Job{}, ErrNoMonitorAgent
	}
	t := httpTarget(*job, len(job.Paths), path)
	now := j.now().UTC()
	if err := j.commitLocked(func() {
		job.Paths = append(job.Paths, path)
		for _, a := range agents {
			job.Targets = append(job.Targets, AssignedTarget{Agent: a, Target: t})
		}
		j.histories[job.HistoryKey] = append(j.histories[job.HistoryKey], Event{Time: now, Kind: "path-added", Job: job.ID, Detail: path})
	}); err != nil {
		return Job{}, err
	}
	return *cloneJob(j.byID[id]), nil
}

// Delete removes a job. Its (ip, origin) history is kept, so a later job for
// the same identity continues the same history.
func (j *Jobs) Delete(id string) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	job, ok := j.byID[id]
	if !ok {
		return ErrNotFound
	}
	now := j.now().UTC()
	return j.commitLocked(func() {
		delete(j.byID, id)
		j.histories[job.HistoryKey] = append(j.histories[job.HistoryKey], Event{Time: now, Kind: "deleted", Job: id})
	})
}

// Active returns the job holding the single-active-job lock (the lowest id),
// if any job exists.
func (j *Jobs) Active() (Job, bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	job, ok := j.activeLocked()
	if !ok {
		return Job{}, false
	}
	return *cloneJob(&job), true
}

func (j *Jobs) activeLocked() (Job, bool) {
	var best *Job
	for _, job := range j.byID {
		if best == nil || job.ID < best.ID {
			best = job
		}
	}
	if best == nil {
		return Job{}, false
	}
	return *best, true
}

// Get returns a copy of the job.
func (j *Jobs) Get(id string) (Job, bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	job, ok := j.byID[id]
	if !ok {
		return Job{}, false
	}
	return *cloneJob(job), true
}

// Find returns the job for an exact (ip, origin) identity. origin "" finds the
// origin-less job. ip and origin are normalised first.
func (j *Jobs) Find(ip, origin string) (Job, bool) {
	if addr, err := netip.ParseAddr(strings.TrimSpace(ip)); err == nil {
		ip = addr.Unmap().String()
	}
	if strings.TrimSpace(origin) != "" {
		if o, err := NormalizeOrigin(origin); err == nil {
			origin = o
		}
	}
	key := HistoryKey(ip, origin)
	j.mu.Lock()
	defer j.mu.Unlock()
	for _, job := range j.byID {
		if job.HistoryKey == key {
			return *cloneJob(job), true
		}
	}
	return Job{}, false
}

// List returns all jobs ordered by id.
func (j *Jobs) List() []Job {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.listLocked()
}

// ConfigSnapshot returns jobs and defaults from the same commit.
func (j *Jobs) ConfigSnapshot() ([]Job, Settings) {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.listLocked(), cloneSettings(j.settings)
}

func (j *Jobs) listLocked() []Job {
	out := make([]Job, 0, len(j.byID))
	for _, job := range j.byID {
		out = append(out, *cloneJob(job))
	}
	sort.Slice(out, func(a, b int) bool { return out[a].ID < out[b].ID })
	return out
}

// History returns the events of an (ip, origin) history, oldest first.
func (j *Jobs) History(ip, origin string) []Event {
	if addr, err := netip.ParseAddr(strings.TrimSpace(ip)); err == nil {
		ip = addr.Unmap().String()
	}
	if o, err := NormalizeOrigin(origin); err == nil && origin != "" {
		origin = o
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	return slices.Clone(j.histories[HistoryKey(ip, origin)])
}

// HistoryKeyFor maps a target id (as pushed in a probe.Config) to the
// (ip, origin) history its results belong to. It implements HistoryResolver.
func (j *Jobs) HistoryKeyFor(targetID string) (string, bool) {
	id, _, _ := strings.Cut(targetID, "/")
	j.mu.Lock()
	defer j.mu.Unlock()
	job, ok := j.byID[id]
	if !ok {
		return "", false
	}
	return job.HistoryKey, true
}

// AgentLoad returns the number of targets assigned to each monitor agent.
func (j *Jobs) AgentLoad() map[string]int {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.loadLocked()
}

// Settings returns the server-wide probe settings.
func (j *Jobs) Settings() Settings {
	j.mu.Lock()
	defer j.mu.Unlock()
	return cloneSettings(j.settings)
}

// SetSettings replaces and persists the server-wide probe settings (global
// default interval and per-type timeouts).
func (j *Jobs) SetSettings(s Settings) error {
	if s.IntervalMS <= 0 {
		return errors.New("monitor: interval_ms must be positive")
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	s = cloneSettings(s)
	return j.commitLocked(func() { j.settings = s })
}

// SetTargetInterval sets the per-target frequency override for one target (0
// clears it); the next ConfigFor carries it.
func (j *Jobs) SetTargetInterval(jobID, targetID string, interval time.Duration) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	job, ok := j.byID[jobID]
	if !ok {
		return ErrNotFound
	}
	var idx []int
	for i := range job.Targets {
		if job.Targets[i].Target.ID == targetID {
			idx = append(idx, i)
		}
	}
	if len(idx) == 0 {
		return ErrNotFound
	}
	ms := int(interval / time.Millisecond)
	// The same target id exists once per agent: update every copy.
	return j.commitLocked(func() {
		for _, i := range idx {
			job.Targets[i].Target.IntervalMS = ms
		}
	})
}

// ConfigFor builds the probe.Config to push to one monitor agent: the global
// frequency and timeouts plus the targets assigned to it.
func (j *Jobs) ConfigFor(agent string) probe.Config {
	j.mu.Lock()
	defer j.mu.Unlock()
	cfg := probe.Config{
		IntervalMS: j.settings.IntervalMS,
		TimeoutMS:  cloneSettings(j.settings).TimeoutMS,
		Targets:    []probe.Target{},
	}
	ids := make([]string, 0, len(j.byID))
	for id := range j.byID {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		for _, at := range j.byID[id].Targets {
			if at.Agent == agent {
				cfg.Targets = append(cfg.Targets, at.Target)
			}
		}
	}
	return cfg
}

// loadLocked counts targets per agent across all jobs.
func (j *Jobs) loadLocked() map[string]int {
	load := map[string]int{}
	for _, job := range j.byID {
		for _, at := range job.Targets {
			load[at.Agent]++
		}
	}
	return load
}

// agentsOf lists the distinct agents of an expanded target list, in order.
func agentsOf(ts []AssignedTarget) []string {
	var out []string
	for _, at := range ts {
		if at.Agent != "" && !slices.Contains(out, at.Agent) {
			out = append(out, at.Agent)
		}
	}
	return out
}

// initialTargets derives the probe targets of a new job. When ProbeTypes is
// empty it uses the defaults (ICMP to the ip, plus TCP connect and one HTTP
// probe per path when an origin is set); otherwise it builds targets for the
// selected probe types (including DNS).
func initialTargets(job Job) []probe.Target {
	if len(job.ProbeTypes) == 0 {
		ts := []probe.Target{{ID: job.ID + "/icmp", Type: probe.TypeICMP, Address: job.IP}}
		if job.Origin == "" {
			return ts
		}
		u, _ := url.Parse(job.Origin) // already normalised
		ts = append(ts, probe.Target{ID: job.ID + "/tcp", Type: probe.TypeTCP, Address: u.Host, IP: job.IP})
		for i, p := range job.Paths {
			ts = append(ts, httpTarget(job, i, p))
		}
		return ts
	}
	var u *url.URL
	if job.Origin != "" {
		u, _ = url.Parse(job.Origin)
	}
	var ts []probe.Target
	for _, pt := range job.ProbeTypes {
		switch pt {
		case probe.TypeICMP:
			ts = append(ts, probe.Target{ID: job.ID + "/icmp", Type: probe.TypeICMP, Address: job.IP})
		case probe.TypeTCP:
			if u != nil {
				ts = append(ts, probe.Target{ID: job.ID + "/tcp", Type: probe.TypeTCP, Address: u.Host, IP: job.IP})
			}
		case probe.TypeHTTP:
			if u != nil {
				for i, p := range job.Paths {
					ts = append(ts, httpTarget(job, i, p))
				}
			}
		case probe.TypeDNS:
			name := job.DNSName
			if name == "" && u != nil {
				name = u.Hostname()
			}
			if name != "" {
				ts = append(ts, dnsTarget(job, name))
			}
		}
	}
	return ts
}

func httpTarget(job Job, n int, path string) probe.Target {
	return probe.Target{ID: fmt.Sprintf("%s/http/%d", job.ID, n), Type: probe.TypeHTTP, Address: job.Origin + path, IP: job.IP}
}

func dnsTarget(job Job, name string) probe.Target {
	return probe.Target{ID: job.ID + "/dns", Type: probe.TypeDNS, Address: name, Server: job.DNSServer}
}

func normalizeProbeTypes(raw []probe.Type) ([]probe.Type, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	out := make([]probe.Type, 0, len(raw))
	for _, r := range raw {
		pt := probe.Type(strings.ToLower(strings.TrimSpace(string(r))))
		switch pt {
		case probe.TypeICMP, probe.TypeTCP, probe.TypeHTTP, probe.TypeDNS:
		default:
			return nil, fmt.Errorf("%w: %q", ErrBadProbeType, r)
		}
		if !slices.Contains(out, pt) {
			out = append(out, pt)
		}
	}
	return out, nil
}

func normalizeDNSSpec(rawName, rawServer, origin string, required bool) (name, server string, err error) {
	name = strings.TrimSpace(rawName)
	if name != "" {
		if strings.ContainsAny(name, " \t\r\n/\\") {
			return "", "", fmt.Errorf("%w: invalid query name %q", ErrDNSNameRequired, name)
		}
		name = strings.ToLower(strings.TrimSuffix(name, "."))
	}
	if name == "" && required && origin != "" {
		u, _ := url.Parse(origin)
		name = u.Hostname()
	}
	if required && name == "" {
		return "", "", ErrDNSNameRequired
	}
	server = strings.TrimSpace(rawServer)
	if server != "" {
		server, err = normalizeDNSServer(server)
		if err != nil {
			return "", "", err
		}
	}
	return name, server, nil
}

func normalizeDNSServer(raw string) (string, error) {
	if host, port, err := net.SplitHostPort(raw); err == nil {
		if strings.TrimSpace(host) == "" {
			return "", fmt.Errorf("%w: missing host", ErrBadDNSServer)
		}
		n, perr := strconv.Atoi(port)
		if perr != nil || n < 1 || n > 65535 {
			return "", fmt.Errorf("%w: bad port %q", ErrBadDNSServer, port)
		}
		return net.JoinHostPort(host, port), nil
	}
	if addr, err := netip.ParseAddr(raw); err == nil {
		return net.JoinHostPort(addr.Unmap().String(), "53"), nil
	}
	if strings.ContainsAny(raw, " \t\r\n:/\\") {
		return "", fmt.Errorf("%w: %q", ErrBadDNSServer, raw)
	}
	return net.JoinHostPort(raw, "53"), nil
}

func cloneJob(job *Job) *Job {
	c := *job
	c.Paths = slices.Clone(job.Paths)
	c.ProbeTypes = slices.Clone(job.ProbeTypes)
	c.Agents = slices.Clone(job.Agents)
	c.Targets = slices.Clone(job.Targets)
	return &c
}

func cloneSettings(s Settings) Settings {
	c := Settings{IntervalMS: s.IntervalMS, TimeoutMS: map[probe.Type]int{}}
	for k, v := range s.TimeoutMS {
		c.TimeoutMS[k] = v
	}
	return c
}

// commitLocked applies mutate and persists the result atomically. If saving
// fails the in-memory state is restored, so memory never runs ahead of disk.
func (j *Jobs) commitLocked(mutate func()) error {
	before := j.snapshotLocked()
	mutate()
	if err := j.saveLocked(); err != nil {
		j.restoreLocked(before)
		return err
	}
	if j.onCommit != nil {
		j.onCommit()
	}
	return nil
}

func (j *Jobs) snapshotLocked() jobsFile {
	f := jobsFile{Version: jobsFormatVersion, NextSeq: j.seq, Settings: cloneSettings(j.settings), Histories: map[string][]Event{}}
	for _, job := range j.byID {
		f.Jobs = append(f.Jobs, *cloneJob(job))
	}
	sort.Slice(f.Jobs, func(a, b int) bool { return f.Jobs[a].ID < f.Jobs[b].ID })
	for k, v := range j.histories {
		f.Histories[k] = slices.Clone(v)
	}
	return f
}

func (j *Jobs) restoreLocked(f jobsFile) {
	j.seq, j.settings = f.NextSeq, f.Settings
	j.byID = map[string]*Job{}
	for i := range f.Jobs {
		job := f.Jobs[i]
		j.byID[job.ID] = &job
	}
	j.histories = f.Histories
}

// saveLocked writes the jobs file atomically (temp file in the same
// directory, fsync, rename).
func (j *Jobs) saveLocked() error {
	data, err := json.MarshalIndent(j.snapshotLocked(), "", "  ")
	if err != nil {
		return fmt.Errorf("monitor: encode jobs: %w", err)
	}
	data = append(data, '\n')
	if err := os.MkdirAll(j.dir, 0o750); err != nil {
		return fmt.Errorf("monitor: create %s: %w", j.dir, err)
	}
	tmp, err := os.CreateTemp(j.dir, JobsFileName+".*.tmp")
	if err != nil {
		return fmt.Errorf("monitor: temp file: %w", err)
	}
	name := tmp.Name()
	fail := func(what string, err error) error {
		_ = tmp.Close()
		_ = os.Remove(name)
		return fmt.Errorf("monitor: %s: %w", what, err)
	}
	if err := tmp.Chmod(0o600); err != nil {
		return fail("chmod temp file", err)
	}
	if _, err := tmp.Write(data); err != nil {
		return fail("write temp file", err)
	}
	if err := tmp.Sync(); err != nil {
		return fail("sync temp file", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(name)
		return fmt.Errorf("monitor: close temp file: %w", err)
	}
	if err := os.Rename(name, j.path()); err != nil {
		_ = os.Remove(name)
		return fmt.Errorf("monitor: replace %s: %w", j.path(), err)
	}
	if d, err := os.Open(j.dir); err == nil { // best effort: persist the rename
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}
