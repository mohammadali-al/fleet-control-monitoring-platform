package fleet

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/backup"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/channel"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/config"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/evidence"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/monitor"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/registry"
)

// The Observe and Admin half of the manager: the backends behind the panel's
// Evidence, Backup, Monitor data and Watchdog pages. They are optional; a
// Manager without Observe simply answers those pages with "not configured".

// ErrBusy means the operation is already running (a pull for that machine, a
// backup, an import). The panel maps it to 409.
var ErrBusy = errors.New("fleet: already running")

// Observe is the set of backends the Observe/Admin pages read and drive. Any
// field may be nil (that page then reports that it is not configured).
type Observe struct {
	// Archive is the main-server evidence archive (internal/evidence).
	Archive *evidence.Archive
	// Backup is the backup service (internal/backup).
	Backup *backup.Service
	// Jobs are the monitor jobs; Series holds the recent probe results (it is
	// the live monitor sink). Store, when non-nil, is the persistent
	// time-series store (VictoriaMetrics) fed alongside Series and queried for
	// history ranges. Ingest is built from them by SetObserve.
	Jobs   *monitor.Jobs
	Series *Series
	Store  monitor.HistoryStore
	// Resources shares Store's client when it supports resource writes.
	Resources monitor.ResourceSink
	// Profile is the stored watchdog policy profile.
	Profile *PolicyStore
	// Log receives errors of background runs.
	Log *slog.Logger
	// DiskSampleInterval tunes how often archive disk pressure is sampled
	// centrally (defaults to 30s when zero).
	DiskSampleInterval time.Duration
}

// ObserveOptions tunes OpenObserveWithOptions.
type ObserveOptions struct {
	Logger             *slog.Logger
	MonitorStore       config.MonitorStoreConfig
	DiskSampleInterval time.Duration
}

const (
	EventMonitorSamples    = "monitor_samples"
	EventMonitorJobs       = "monitor_jobs"
	EventArchiveChanged    = "archive_changed"
	EventArchiveDisk       = "archive_disk"
	EventEvidenceSync      = "evidence_sync"
	EventMachineConnection = "machine_connection"
	EventCommandMeta       = "command_meta"
	EventWatchdogHost      = "watchdog_host"
	EventWatchdogEvents    = "watchdog_events"
	EventWatchdogPolicy    = "watchdog_policy"
	EventWatchdogDay       = "watchdog_day"
	EventBackup            = "backup"

	defaultDiskSampleInterval = 30 * time.Second
	maxRecentBackupJobs       = 16
)

// OpenObserve opens every backend under dataDir (D-0006): the archive
// (archive/), the backup state (config/), the monitor jobs (monitor/) and the
// watchdog profile (watchdog/).
func OpenObserve(dataDir string, log *slog.Logger) (*Observe, error) {
	return OpenObserveWithOptions(dataDir, ObserveOptions{Logger: log})
}

// OpenObserveWithOptions opens the Observe backends with optional settings such
// as the persistent monitor time-series store.
func OpenObserveWithOptions(dataDir string, opt ObserveOptions) (*Observe, error) {
	log := opt.Logger
	if log == nil {
		log = slog.Default()
	}
	arch, err := evidence.OpenArchive(dataDir, evidence.ArchiveOptions{Log: log})
	if err != nil {
		return nil, err
	}
	bk, err := backup.Open(dataDir, backup.Options{Log: log})
	if err != nil {
		return nil, err
	}
	jobs, err := monitor.OpenJobs(dataDir)
	if err != nil {
		return nil, err
	}
	var tsdb monitor.HistoryStore
	var resources monitor.ResourceSink
	if opt.MonitorStore.Addr != "" {
		vm, err := monitor.NewVMStore(monitor.VMStoreConfig{
			Addr:      opt.MonitorStore.Addr,
			Retention: opt.MonitorStore.RetentionOrDefault(),
		})
		if err != nil {
			return nil, err
		}
		tsdb = vm
		resources = vm
	}
	return &Observe{Archive: arch, Backup: bk, Jobs: jobs, Series: NewSeries(0), Store: tsdb, Resources: resources, Profile: NewPolicyStore(dataDir), Log: log, DiskSampleInterval: opt.DiskSampleInterval}, nil
}

// SetObserve binds the Observe backends: it routes evidence sync traffic,
// binds the monitor jobs and sink (SetMonitor) and the watchdog profile
// (SetWatchdog), and starts the backup Run loop (it ends with the manager's
// context). Call it before Start, or after (the loop then starts at once).
func (m *Manager) SetObserve(o *Observe) {
	if o == nil {
		return
	}
	if o.Log == nil {
		o.Log = m.log
	}
	m.omx.Lock()
	m.obs = o
	m.omx.Unlock()
	resources := o.Resources
	if resources == nil {
		resources, _ = o.Store.(monitor.ResourceSink)
	}
	m.resMu.Lock()
	m.resourceSink = resources
	m.resMu.Unlock()

	if o.Series != nil {
		o.Series.OnWrite(func() { m.bus.MarkDirty(EventMonitorSamples, "") })
	}
	if o.Archive != nil {
		o.Archive.OnChange(func(machine, session string) {
			m.bus.MarkDirty(EventArchiveChanged, machine+"\x00"+session)
		})
		o.Archive.OnDiskChange(func(_ evidence.DiskState, _ float64) {
			m.bus.MarkDirty(EventArchiveDisk, "")
		})
	}
	if o.Jobs != nil {
		o.Jobs.OnCommit(func() { m.bus.MarkDirty(EventMonitorJobs, "") })
		src := MonitorSource{ConfigFor: o.Jobs.ConfigFor}
		var sinks []monitor.Sink
		if o.Series != nil {
			sinks = append(sinks, o.Series)
		}
		if o.Store != nil {
			sinks = append(sinks, o.Store)
		}
		switch len(sinks) {
		case 1:
			src.Ingest = monitor.NewIngestor(sinks[0], o.Jobs.HistoryKeyFor)
		case 2:
			src.Ingest = monitor.NewIngestor(monitor.NewMultiSink(sinks...), o.Jobs.HistoryKeyFor)
		}
		m.SetMonitor(src)
	}
	if o.Profile != nil {
		o.Profile.OnSave(func() { m.bus.MarkDirty(EventWatchdogPolicy, "") })
		m.SetWatchdog(WatchdogSource{
			PolicyFor: o.Profile.PolicyFor,
			OnEvent:   func(_ string, ev WatchdogEvent) { m.publishWatchdog(ev) },
		})
	}
	if o.Backup != nil {
		o.Backup.OnChange(func(what string) { m.onBackupServiceChange(what) })
		o.Backup.OnTick(func(now time.Time) { m.evaluateBackupDeadlines(now) })
		m.evaluateBackupDeadlines(o.Backup.Now())
		m.bus.MarkDirty(EventBackup, "config")
	}
	m.startObserveLoops()
}

// EnableObserve opens the backends under dataDir and binds them
// (OpenObserveWithOptions + SetObserve).
func (m *Manager) EnableObserve(dataDir string) error {
	o, err := OpenObserveWithOptions(dataDir, ObserveOptions{
		Logger:       m.log,
		MonitorStore: m.cfg.MonitorStore,
	})
	if err != nil {
		return err
	}
	m.SetObserve(o)
	return nil
}

// Observe returns the bound backends, or nil when none were bound.
func (m *Manager) Observe() *Observe {
	m.omx.Lock()
	defer m.omx.Unlock()
	return m.obs
}

// startObserveLoops starts the backup Run loop and central archive disk
// sampler once, when the manager is running and the corresponding backend is
// bound. Call it before Start, or after (loops start at once).
func (m *Manager) startObserveLoops() {
	m.mu.Lock()
	ctx, closed := m.ctx, m.closed
	m.mu.Unlock()
	m.omx.Lock()
	o := m.obs
	startBackup := ctx != nil && !closed && o != nil && o.Backup != nil && !m.loopsStarted
	if startBackup {
		m.loopsStarted = true
	}
	startDisk := ctx != nil && !closed && o != nil && o.Archive != nil && !m.diskLoopStarted
	if startDisk {
		m.diskLoopStarted = true
	}
	m.omx.Unlock()
	if startBackup {
		m.wg.Add(1)
		go func() {
			defer m.wg.Done()
			o.Backup.Run(ctx)
		}()
	}
	if startDisk {
		interval := o.DiskSampleInterval
		if interval <= 0 {
			interval = defaultDiskSampleInterval
		}
		m.wg.Add(1)
		go func() {
			defer m.wg.Done()
			_, _ = o.Archive.Guard()
			t := time.NewTicker(interval)
			defer t.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-t.C:
					_, _ = o.Archive.Guard()
				}
			}
		}()
	}
}

// ---- evidence sync ----

// SyncStatus is the state of the evidence pull of one machine.
type SyncStatus struct {
	Machine  string    `json:"machine"`
	State    string    `json:"state"` // idle | pulling | done | failed
	Started  time.Time `json:"started,omitempty"`
	Finished time.Time `json:"finished,omitempty"`
	Trigger  string    `json:"trigger,omitempty"` // pull | push
	// The last finished sync: segments in the agent's manifest, fetched this
	// time, resumed, rejected (bad SHA-256) and already archived.
	Segments int    `json:"segments"`
	Fetched  int    `json:"fetched"`
	Resumed  int    `json:"resumed"`
	Rejected int    `json:"rejected"`
	Skipped  int    `json:"skipped"`
	Bytes    int64  `json:"bytes"`
	Error    string `json:"error,omitempty"`
}

const pullTimeout = 30 * time.Minute

// syncerFor returns the evidence syncer of a node, creating it on first use.
func (m *Manager) syncerFor(n *node) *evidence.Syncer {
	o := m.Observe()
	if o == nil || o.Archive == nil {
		return nil
	}
	m.omx.Lock()
	defer m.omx.Unlock()
	if s := m.syncers[n.id]; s != nil && s.node == n {
		return s.syncer
	}
	id := n.id
	sy, err := evidence.NewSyncer(evidence.SyncerConfig{
		Machine:      id,
		Archive:      o.Archive,
		Sender:       senderFunc(func(ctx context.Context, env channel.Envelope) error { return n.link.Send(ctx, env) }),
		OnPushAccept: func() func(evidence.Result, error) { return m.startPushSync(id) },
		Log:          m.log,
	})
	if err != nil {
		m.log.Warn("evidence syncer", "component", "fleet", "machine", id, "err", err)
		return nil
	}
	m.syncers[id] = &nodeSyncer{node: n, syncer: sy}
	return sy
}

type nodeSyncer struct {
	node   *node
	syncer *evidence.Syncer
}

// evidenceHandle routes an ev-manifest or ev-chunk envelope from a worker
// agent to its syncer (a pull waiting for it, or an idle-push offer).
func (m *Manager) evidenceHandle(ctx context.Context, n *node, env channel.Envelope) {
	if sy := m.syncerFor(n); sy != nil {
		sy.Handle(ctx, env)
		return
	}
	m.log.Debug("evidence message dropped: no archive configured", "component", "fleet", "machine", n.id, "type", env.Type)
}

func (m *Manager) beginSyncLocked(machine, trigger string, started time.Time) uint64 {
	m.syncSeq++
	token := m.syncSeq
	prev := m.sync[machine]
	m.syncTokens[machine] = token
	m.sync[machine] = SyncStatus{
		Machine:  machine,
		State:    "pulling",
		Started:  started,
		Trigger:  trigger,
		Segments: prev.Segments,
		Fetched:  prev.Fetched,
		Resumed:  prev.Resumed,
		Skipped:  prev.Skipped,
		Rejected: prev.Rejected,
	}
	return token
}

func (m *Manager) startPushSync(machine string) func(evidence.Result, error) {
	started := time.Now()
	m.omx.Lock()
	token := m.beginSyncLocked(machine, "push", started)
	m.omx.Unlock()
	m.bus.MarkDirty(EventEvidenceSync, machine)
	return func(res evidence.Result, err error) {
		m.finishSync(machine, token, "push", started, res, err)
	}
}

func (m *Manager) finishSync(machine string, token uint64, trigger string, started time.Time, res evidence.Result, err error) {
	st := SyncStatus{
		Machine: machine, State: "done", Started: started, Finished: time.Now(), Trigger: trigger,
		Segments: len(res.Fetched) + res.Skipped + len(res.Rejected), Fetched: len(res.Fetched), Resumed: len(res.Resumed),
		Rejected: len(res.Rejected), Skipped: res.Skipped, Bytes: res.Bytes,
	}
	if err != nil {
		st.State, st.Error = "failed", err.Error()
	}
	m.omx.Lock()
	if m.syncTokens[machine] != token {
		m.omx.Unlock()
		return
	}
	m.sync[machine] = st
	m.omx.Unlock()
	m.bus.MarkDirty(EventEvidenceSync, machine)
	m.log.Info("evidence sync finished", "component", "fleet", "machine", machine, "trigger", trigger, "state", st.State,
		"fetched", st.Fetched, "rejected", st.Rejected, "bytes", st.Bytes, "err", st.Error)
}

// PullEvidence starts a pull from one worker agent in the background: its
// manifest is compared with the archive and the missing or changed segments
// are fetched and verified. Progress and the outcome show in SyncStatuses.
func (m *Manager) PullEvidence(machine string) error {
	o := m.Observe()
	if o == nil || o.Archive == nil {
		return ErrUnavailable
	}
	n, err := m.target(machine)
	if err != nil {
		return err
	}
	if mc, ok := m.cfg.Registry.Get(machine); !ok || mc.Role != registry.RoleWorker {
		return ErrUnknown
	}
	sy := m.syncerFor(n)
	if sy == nil {
		return ErrUnavailable
	}
	if err := o.Archive.CheckIntake(); err != nil {
		return fmt.Errorf("%w: %v", ErrBadRequest, err)
	}
	started := time.Now()
	m.omx.Lock()
	if m.sync[machine].State == "pulling" {
		m.omx.Unlock()
		return ErrBusy
	}
	token := m.beginSyncLocked(machine, "pull", started)
	m.omx.Unlock()
	m.bus.MarkDirty(EventEvidenceSync, machine)

	m.mu.Lock()
	parent := m.ctx
	m.mu.Unlock()
	if parent == nil {
		parent = context.Background()
	}
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		ctx, cancel := context.WithTimeout(parent, pullTimeout)
		defer cancel()
		res, err := sy.Pull(ctx)
		m.finishSync(machine, token, "pull", started, res, err)
	}()
	return nil
}

// SyncStatuses returns the last known evidence sync state per machine.
func (m *Manager) SyncStatuses() map[string]SyncStatus {
	m.omx.Lock()
	defer m.omx.Unlock()
	out := make(map[string]SyncStatus, len(m.sync))
	for k, v := range m.sync {
		out[k] = v
	}
	return out
}

// ---- backup runs ----

// BackupJob is the state of the last operator-started backup or import.
type BackupJob struct {
	ID        string    `json:"id,omitempty"`
	Kind      string    `json:"kind"`  // backup | import
	State     string    `json:"state"` // running | done | failed
	Started   time.Time `json:"started"`
	Finished  time.Time `json:"finished,omitempty"`
	Summary   string    `json:"summary,omitempty"`
	Error     string    `json:"error,omitempty"`
	Uploaded  int       `json:"uploaded"`
	Replaced  int       `json:"replaced"`
	Same      int       `json:"unchanged"`
	Failed    int       `json:"failed"`
	Bytes     int64     `json:"bytes"`
	// Conflicts lists local files an import kept because they differ.
	Conflicts []string `json:"conflicts,omitempty"`
}

func cloneBackupJob(j BackupJob) BackupJob {
	if len(j.Conflicts) > 0 {
		j.Conflicts = append([]string(nil), j.Conflicts...)
	}
	return j
}

func cloneBackupJobPtr(j *BackupJob) *BackupJob {
	if j == nil {
		return nil
	}
	c := cloneBackupJob(*j)
	return &c
}

// StartBackup runs "back up now" in the background. ErrBusy if a backup or
// import started here is running; backup.ErrBackupRunning covers a scheduled
// run that is in progress.
func (m *Manager) StartBackup() error {
	_, err := m.StartBackupJob()
	return err
}

// StartBackupJob runs "back up now" in the background and returns the accepted
// job captured at creation time with its stable run identity.
func (m *Manager) StartBackupJob() (BackupJob, error) {
	return m.startBackupJob("backup", func(ctx context.Context, bk *backup.Service, runID string) BackupJob {
		res, err := bk.BackupNowWithID(ctx, runID)
		j := BackupJob{}
		if res != nil {
			j.Uploaded, j.Replaced, j.Same, j.Failed, j.Bytes = len(res.Uploaded), len(res.Replaced), res.Unchanged, len(res.Errors), res.Bytes
		}
		if err != nil {
			j.Error = err.Error()
		} else {
			j.Summary = fmt.Sprintf("%d file(s) uploaded, %d already on the backup", j.Uploaded, j.Same)
		}
		return j
	})
}

// StartImport restores from the backup server in the background.
func (m *Manager) StartImport(overwrite bool) error {
	_, err := m.StartImportJob(overwrite)
	return err
}

// StartImportJob restores from the backup server in the background and returns
// the accepted job captured at creation time with its stable run identity.
func (m *Manager) StartImportJob(overwrite bool) (BackupJob, error) {
	return m.startBackupJob("import", func(ctx context.Context, bk *backup.Service, _ string) BackupJob {
		res, err := bk.Restore(ctx, backup.RestoreOptions{
			Overwrite: overwrite,
			OnArchiveDir: func(machine string) {
				if o := m.Observe(); o != nil && o.Archive != nil {
					o.Archive.Restored(machine)
				}
			},
		})
		j := BackupJob{}
		if res != nil {
			j.Uploaded, j.Same, j.Failed, j.Bytes, j.Conflicts = len(res.Restored), res.Unchanged, len(res.Errors), res.Bytes, res.Conflicts
		}
		if err != nil {
			j.Error = err.Error()
		} else {
			j.Summary = fmt.Sprintf("%d file(s) restored, %d already identical, %d kept (differ locally)", j.Uploaded, j.Same, len(j.Conflicts))
		}
		return j
	})
}

func (m *Manager) startBackupJob(kind string, run func(context.Context, *backup.Service, string) BackupJob) (BackupJob, error) {
	o := m.Observe()
	if o == nil || o.Backup == nil {
		return BackupJob{}, ErrUnavailable
	}
	if _, ok := o.Backup.Server(); !ok {
		return BackupJob{}, backup.ErrNoServer
	}
	started := o.Backup.Now()
	m.omx.Lock()
	if m.bjob != nil && m.bjob.State == "running" {
		m.omx.Unlock()
		return BackupJob{}, ErrBusy
	}
	m.bjobSeq++
	id := fmt.Sprintf("%s-%d", m.bjobEpoch, m.bjobSeq)
	accepted := BackupJob{ID: id, Kind: kind, State: "running", Started: started}
	m.bjob = cloneBackupJobPtr(&accepted)
	m.omx.Unlock()
	m.bus.MarkDirty(EventBackup, "job")

	m.mu.Lock()
	parent := m.ctx
	m.mu.Unlock()
	if parent == nil {
		parent = context.Background()
	}
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		j := run(parent, o.Backup, id)
		j.ID, j.Kind, j.Started, j.Finished = id, kind, started, o.Backup.Now()
		j.State = "done"
		if j.Error != "" {
			j.State = "failed"
		}
		m.omx.Lock()
		m.bjob = cloneBackupJobPtr(&j)
		m.lastTermJob = cloneBackupJobPtr(&j)
		m.recentTermJobs = append(m.recentTermJobs, cloneBackupJob(j))
		if len(m.recentTermJobs) > maxRecentBackupJobs {
			m.recentTermJobs = append([]BackupJob(nil), m.recentTermJobs[len(m.recentTermJobs)-maxRecentBackupJobs:]...)
		}
		m.omx.Unlock()
		m.bus.MarkDirty(EventBackup, "job")
		if j.Error != "" {
			m.log.Warn("backup job failed", "component", "fleet", "kind", kind, "id", id, "err", j.Error)
		}
	}()
	return accepted, nil
}

// BackupJobStatus returns the last operator-started backup or import, if any.
func (m *Manager) BackupJobStatus() (BackupJob, bool) {
	m.omx.Lock()
	defer m.omx.Unlock()
	if m.bjob == nil {
		return BackupJob{}, false
	}
	return cloneBackupJob(*m.bjob), true
}

// BackupJobSnapshot returns detached copies of the current/latest job, the
// retained last terminal job, and the bounded tail of recent terminal jobs.
func (m *Manager) BackupJobSnapshot() (cur *BackupJob, lastTerm *BackupJob, recent []BackupJob) {
	m.omx.Lock()
	defer m.omx.Unlock()
	cur = cloneBackupJobPtr(m.bjob)
	lastTerm = cloneBackupJobPtr(m.lastTermJob)
	if len(m.recentTermJobs) > 0 {
		recent = make([]BackupJob, len(m.recentTermJobs))
		for i, j := range m.recentTermJobs {
			recent[i] = cloneBackupJob(j)
		}
	}
	return cur, lastTerm, recent
}

func (m *Manager) onBackupServiceChange(what string) {
	if what != "reminder" {
		if o := m.Observe(); o != nil && o.Backup != nil {
			m.evaluateBackupDeadlines(o.Backup.Now())
		}
	}
	m.bus.MarkDirty(EventBackup, what)
}

func (m *Manager) evaluateBackupDeadlines(now time.Time) {
	o := m.Observe()
	if o == nil || o.Backup == nil {
		return
	}
	sc := o.Backup.Schedule()
	_, hasSrv := o.Backup.Server()
	last, hasLast := o.Backup.LastBackup()
	var schedNext string
	if sc.Enabled {
		schedNext = sc.Next(now).Format(time.RFC3339)
	}
	day := now.Format("2006-01-02")

	m.omx.Lock()
	needEval := m.rem.day != day || (!m.rem.have && !m.rem.dismissed)
	m.omx.Unlock()

	var evalRem backup.Reminder
	var haveEval bool
	if needEval {
		evalRem, haveEval = o.Backup.Reminder(now)
	}

	m.omx.Lock()
	remChanged := false
	if m.rem.day != day {
		m.rem = reminderState{day: day}
		if haveEval {
			m.rem.r, m.rem.have = evalRem, true
		}
		remChanged = true
	} else if needEval && haveEval && !m.rem.dismissed && !m.rem.have {
		m.rem.r, m.rem.have = evalRem, true
		remChanged = true
	}
	if m.rem.day == day && m.rem.have {
		switch {
		case m.rem.r.Kind == backup.ReminderNoServer && hasSrv:
			m.rem.have = false
			remChanged = true
		case m.rem.r.Kind == backup.ReminderStale && hasLast && last.OK && now.Sub(last.Finished) <= backup.ReminderInterval:
			m.rem.have = false
			remChanged = true
		}
	}
	schedChanged := schedNext != m.lastSchedNext
	if schedChanged {
		m.lastSchedNext = schedNext
	}
	m.omx.Unlock()

	if schedChanged {
		m.bus.MarkDirty(EventBackup, "schedule")
	}
	if remChanged {
		m.bus.MarkDirty(EventBackup, "reminder")
	}
}

// BackupReminder returns today's backup reminder (at most one per local
// calendar day: the service marks it delivered, so it is held here until the
// operator dismisses it or the day ends).
func (m *Manager) BackupReminder(now time.Time) (backup.Reminder, bool) {
	o := m.Observe()
	if o == nil || o.Backup == nil {
		return backup.Reminder{}, false
	}
	m.evaluateBackupDeadlines(now)
	return m.BackupReminderView(now)
}

// BackupReminderView reads the current day's cached reminder state without
// triggering delivery side effects.
func (m *Manager) BackupReminderView(now time.Time) (backup.Reminder, bool) {
	o := m.Observe()
	if o == nil || o.Backup == nil {
		return backup.Reminder{}, false
	}
	day := now.Format("2006-01-02")
	m.omx.Lock()
	defer m.omx.Unlock()
	if m.rem.day != day || !m.rem.have || m.rem.dismissed {
		return backup.Reminder{}, false
	}
	return m.rem.r, true
}

// DismissBackupReminder hides today's reminder (it comes back tomorrow if the
// backup is still due).
func (m *Manager) DismissBackupReminder(now time.Time) {
	day := now.Format("2006-01-02")
	m.omx.Lock()
	changed := false
	if m.rem.day != day {
		m.rem = reminderState{day: day, dismissed: true}
		changed = true
	} else if !m.rem.dismissed {
		m.rem.dismissed = true
		changed = true
	}
	m.omx.Unlock()
	if changed {
		m.bus.MarkDirty(EventBackup, "reminder")
	}
}

type reminderState struct {
	day       string
	r         backup.Reminder
	have      bool
	dismissed bool
}

// observeState is the manager's Observe bookkeeping (guarded by omx).
type observeState struct {
	omx             sync.Mutex
	obs             *Observe
	loopsStarted    bool
	diskLoopStarted bool
	syncers         map[string]*nodeSyncer
	sync            map[string]SyncStatus
	syncTokens      map[string]uint64
	syncSeq         uint64
	bjobEpoch       string
	bjobSeq         uint64
	bjob            *BackupJob
	lastTermJob     *BackupJob
	recentTermJobs  []BackupJob
	lastSchedNext   string
	rem             reminderState
	wdsubs          map[int]chan WatchdogEvent
	wdnext          int
}

func newObserveState() observeState {
	var epochBytes [8]byte
	_, _ = rand.Read(epochBytes[:])
	return observeState{
		syncers:    map[string]*nodeSyncer{},
		sync:       map[string]SyncStatus{},
		syncTokens: map[string]uint64{},
		bjobEpoch:  hex.EncodeToString(epochBytes[:]),
		wdsubs:     map[int]chan WatchdogEvent{},
	}
}
