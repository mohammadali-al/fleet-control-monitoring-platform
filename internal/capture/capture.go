package capture

import (
	"context"
	"errors"
	"fmt"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/config"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"
)

// EvidenceDirName is the evidence subtree of the base data dir (D-0006):
// DataDir/evidence/<machine>/.
const EvidenceDirName = "evidence"

// DefaultNFLOGGroupBase is the starting nftables NFLOG group when none is
// configured. Each concurrent session gets a distinct group above the base so
// their captures do not cross-talk.
const DefaultNFLOGGroupBase = 100

// maxNFLOGGroups bounds the per-session group range (NFLOG group is 16-bit).
const maxNFLOGGroups = 1024

// captureBuffer is the packet-source channel depth. A generous buffer keeps the
// capture best-effort and non-blocking: if it fills under burst the source
// drops and counts (§6.3b) rather than back-pressuring the command.
const captureBuffer = 4096

// capturedPacket is one raw outbound IP packet handed from a source to the
// record loop.
type capturedPacket struct {
	data []byte
	ts   time.Time
}

// packetSource yields a session cgroup's outbound packets. The live
// implementation (newLiveSource, Linux + root) binds nftables meta cgroupv2 to
// an NFLOG group; tests inject a fake source. Close stops capture, tears down
// any kernel state, and closes the Packets channel.
type packetSource interface {
	Packets() <-chan capturedPacket
	Drops() uint64
	Close() error
}

// sourceFactory builds a packet source bound to cgroupPath. It is a field on
// the Controller so tests can substitute a synthetic source with no kernel.
type sourceFactory func(cgroupPath string, group int, log *slog.Logger) (packetSource, error)

// Config configures the capture subsystem for one agent.
type Config struct {
	Storage          config.StorageConfig
	Resources        *Resources
	diskCheckNative  func() (DiskStatus, error)
	diskNotifyNative func(DiskStatus)
	DataDir          string        // base data dir (D-0006); evidence/<machine> lives under it
	Machine          string        // machine id, the <machine> path element
	TrimThreshold    int           // payload trim threshold (0 -> DefaultTrimThreshold)
	Segment          SegmentConfig // segment rolling + disk guard
	Reflectors       []string      // public-IP reflector URLs (empty -> DefaultReflectors)
	NFLOGGroup       int           // nftables NFLOG group for the live source
	Log              *slog.Logger
}

// Summary reports what a session capture produced.
type Summary struct {
	Records  int
	Dropped  uint64
	Segments int
}

// SessionMeta carries execution attribution for every captured session.
type SessionMeta struct {
	Command    string    `json:"command"`
	User       string    `json:"user"`
	Host       string    `json:"host"`
	StartTime  time.Time `json:"agent_start_time"`
	Mode       string    `json:"mode,omitempty"`
	ManeuverID string    `json:"maneuver_id,omitempty"`
	RunID      string    `json:"run_id,omitempty"`
	ItemID     string    `json:"item_id,omitempty"`
	Replica    int       `json:"replica,omitempty"`
}

// Controller owns the agent-wide capture state: the public-IP cache (refreshed
// on a timer) and the source-IP resolver. Per session it spins up a
// SessionCapture bound to that session's cgroup.
type Controller struct {
	started   atomic.Bool
	cfg       Config
	log       *slog.Logger
	cache     *PublicIPCache
	resolver  *SourceIPResolver
	newSource sourceFactory

	nativeFault func(string) error
	lifeMu      sync.Mutex
	active      int
	retired     bool
	drained     chan struct{}
	groupSeq    atomic.Uint32
	startOnce   sync.Once
	stopOnce    sync.Once

	diskMu    sync.Mutex
	onDisk    func(DiskStatus)
	lastDisk  DiskStatus
	hasDisk   bool
	diskCheck func(path string, warnPct, pausePct int) (DiskStatus, error)
}

// NewController builds a Controller. It does not start the public-IP refresh
// loop; call Start for that. DataDir and Machine are required.
func NewController(cfg Config) (*Controller, error) {
	if cfg.DataDir == "" {
		return nil, errors.New("capture: DataDir is required")
	}
	if cfg.Machine == "" {
		return nil, errors.New("capture: Machine is required")
	}
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	validation := config.CaptureConfig{StorageConfig: cfg.Storage, TrimThresholdBytes: cfg.TrimThreshold, SegmentMaxBytes: cfg.Segment.MaxBytes, SegmentMaxAgeSeconds: int(cfg.Segment.MaxAge / time.Second), DiskWarnPercent: cfg.Segment.DiskWarnPercent, DiskPausePercent: cfg.Segment.DiskPausePercent, NFLOGGroup: cfg.NFLOGGroup}
	// The internal legacy writer seam supports tiny synthetic roll thresholds;
	// external pushed/file settings still pass their full CaptureConfig validation.
	if !cfg.Storage.Native() {
		validation.SegmentMaxBytes = 0
		validation.SegmentMaxAgeSeconds = 0
	}
	if err := validation.Validate(); err != nil {
		return nil, err
	}
	cfg.Storage = cfg.Storage.Defaults()
	cfg.Segment.withDefaults()
	if cfg.Resources == nil {
		cfg.Resources = NewResources()
		cfg.Resources.Configure(cfg.Storage)
	}
	cache := NewPublicIPCache(NewReflector(cfg.Reflectors), 0)
	return &Controller{
		cfg:      cfg,
		log:      cfg.Log,
		cache:    cache,
		resolver: NewSourceIPResolver(cache),
		newSource: func(path string, group int, log *slog.Logger) (packetSource, error) {
			return newBoundedLiveSource(path, group, cfg.Storage.PacketQueuePackets, log)
		},
		drained:   make(chan struct{}),
		diskCheck: CheckDisk,
	}, nil
}

// Start begins the public-IP refresh loop (boot + every 15 min + on demand).
func (c *Controller) Start(ctx context.Context) {
	c.startOnce.Do(func() { c.cache.Start(ctx); c.started.Store(true) })
}

// RefreshPublicIP forces an immediate reflector refresh (the panel's manual
// button / a network-change signal).
func (c *Controller) RefreshPublicIP() { c.cache.TriggerRefresh() }

// Close stops the refresh loop. Active session captures must be stopped first.
func (c *Controller) Close() {
	c.stopOnce.Do(func() {
		c.startOnce.Do(func() {})
		if c.started.Load() {
			c.cache.Stop()
		}
	})
}

// PublicIP returns the latest cached reflector public-IP result.
func (c *Controller) PublicIP() PublicIPResult { return c.cache.Result() }

// PublicIPCache returns the controller's public-IP reflector cache.
func (c *Controller) PublicIPCache() *PublicIPCache { return c.cache }

// RefreshPublicIPNow resolves the public IP synchronously and updates the cache.
func (c *Controller) RefreshPublicIPNow(ctx context.Context) (PublicIPResult, error) {
	return c.cache.RefreshNow(ctx)
}

// SetOnDiskState registers a callback invoked on disk-guard state transitions
// and returns the last known disk state atomically.
func (c *Controller) SetOnDiskState(fn func(DiskStatus)) (DiskStatus, bool) {
	c.diskMu.Lock()
	c.onDisk = fn
	st, ok := c.lastDisk, c.hasDisk
	c.diskMu.Unlock()
	return st, ok
}

// CheckDisk samples the filesystem holding the machine's evidence directory,
// updates the cached status, and returns it.
func (c *Controller) CheckDisk() (DiskStatus, error) {
	dir := c.machineDir()
	if _, err := os.Stat(dir); err != nil {
		dir = c.cfg.DataDir
	}
	fn := c.diskCheck
	if fn == nil {
		fn = CheckDisk
	}
	st, err := fn(dir, c.cfg.Segment.DiskWarnPercent, c.cfg.Segment.DiskPausePercent)
	if err != nil {
		return DiskStatus{}, err
	}
	c.diskMu.Lock()
	c.lastDisk = st
	c.hasDisk = true
	c.diskMu.Unlock()
	return st, nil
}

func (c *Controller) notifyDisk(st DiskStatus) {
	c.diskMu.Lock()
	c.lastDisk = st
	c.hasDisk = true
	cb := c.onDisk
	c.diskMu.Unlock()
	if cb != nil {
		cb(st)
	}
}

// machineDir is DataDir/evidence/<machine>.
func (c *Controller) machineDir() string {
	return filepath.Join(c.cfg.DataDir, EvidenceDirName, c.cfg.Machine)
}

// Capture starts capturing a session's outbound traffic, bound to its cgroup
// (from internal/exec: Session.ID and Session.CgroupPath). It is wired into the
// executor's OnSessionStart hook. Capture is best-effort and must never block
// the command: a source that cannot be set up (e.g. missing privilege) returns
// an error the caller should log and ignore, letting the command run uncaptured.
func (c *Controller) Capture(sessionID, cgroupPath string) (*SessionCapture, error) {
	return c.CaptureWithMeta(sessionID, cgroupPath, SessionMeta{})
}

// CaptureWithMeta starts capturing a session's outbound traffic bound to its
// cgroup with command metadata retained in its durable session manifest.
func (c *Controller) CaptureWithMeta(sessionID, cgroupPath string, meta SessionMeta) (*SessionCapture, error) {
	if c.cfg.Storage.Native() {
		return c.captureNative(sessionID, cgroupPath, meta)
	}
	sw, err := NewSegmentWriter(c.machineDir(), c.cfg.Machine, c.cfg.Segment, c.log)
	if err != nil {
		return nil, err
	}
	sw.sessionID = sessionID
	sw.SetOnDiskState(c.notifyDisk)
	group, release, err := c.admit()
	if err != nil {
		_ = sw.Close()
		return nil, err
	}
	src, err := c.newSource(cgroupPath, group, c.log)
	if err != nil {
		release()
		_ = sw.Close()
		return nil, fmt.Errorf("capture: start source for %s: %w", sessionID, err)
	}
	sc := c.startSessionWithMeta(sessionID, sw, src, meta)
	sc.release = release
	return sc, nil
}

// nextGroup allocates a distinct NFLOG group for a session.
func (c *Controller) nextGroup() int {
	base := c.cfg.NFLOGGroup
	if base <= 0 {
		base = DefaultNFLOGGroupBase
	}
	n := c.groupSeq.Add(1) - 1
	return base + int(n%maxNFLOGGroups)
}

// startSession wires a writer and source into a running SessionCapture. It is
// the seam tests use with a synthetic source.
func (c *Controller) startSession(sessionID string, sw *SegmentWriter, src packetSource) *SessionCapture {
	return c.startSessionWithMeta(sessionID, sw, src, SessionMeta{})
}

func (c *Controller) startSessionWithMeta(sessionID string, sw *SegmentWriter, src packetSource, meta SessionMeta) *SessionCapture {
	// Also bind writers supplied directly through the synthetic-source seam.
	sw.sessionID = sessionID
	if meta.StartTime.IsZero() {
		meta.StartTime = time.Now()
	}
	rollEvery := c.cfg.Segment.MaxAge
	if rollEvery <= 0 || rollEvery > DefaultSegmentMaxAge {
		rollEvery = DefaultSegmentMaxAge
	}
	if rollEvery > 30*time.Second {
		rollEvery = 30 * time.Second // check staleness often enough to bound ranges
	}
	sc := &SessionCapture{
		SessionID: sessionID,
		Meta:      meta,
		sw:        sw,
		src:       src,
		resolver:  c.resolver,
		trim:      c.cfg.TrimThreshold,
		log:       c.log,
		tick:      rollEvery,
		done:      make(chan struct{}),
	}
	go sc.run()
	return sc
}

// SessionCapture is one session's running capture: it reads packets from the
// source, turns each into a record (resolving the source IP from the packet's
// destination), and appends them to rolling segments.
type SessionCapture struct {
	SessionID string
	Meta      SessionMeta

	native   *nativeSession
	release  func()
	sw       *SegmentWriter
	src      packetSource
	resolver *SourceIPResolver
	trim     int
	log      *slog.Logger
	tick     time.Duration

	done      chan struct{}
	stopOnce  sync.Once
	stopSum   Summary
	stopErr   error
	records   atomic.Int64
	lastDrops uint64
}

// Records returns the number of packets recorded so far (safe to call while the
// capture is running).
func (sc *SessionCapture) Records() int { return int(sc.records.Load()) }

// run is the per-session record loop. It exits when the source closes its
// channel (which Stop triggers via src.Close).
func (sc *SessionCapture) run() {
	defer close(sc.done)
	t := time.NewTicker(sc.tick)
	defer t.Stop()
	pkts := sc.src.Packets()
	for {
		select {
		case <-t.C:
			if sc.native != nil {
				if err := sc.native.stale(); err != nil {
					sc.log.Error("capture: native roll", "err", err)
				}
			} else {
				_ = sc.sw.RollIfStale()
			}
			sc.reconcileDrops()
		case p, ok := <-pkts:
			if !ok {
				return
			}
			sc.handle(p)
		}
	}
}

// handle records one packet. Non-IP or unsupported packets are ignored; a
// disk-paused write is skipped (§6.5), never fatal.
func (sc *SessionCapture) handle(p capturedPacket) {
	d, err := decode(p.data)
	if err != nil {
		return // non-IP / unsupported L4: not recorded
	}
	src := sc.resolver.For(d.dstIP)
	rec := buildFromDecoded(sc.SessionID, p.ts, d, src, sc.trim)
	rec.ManeuverID = sc.Meta.ManeuverID
	rec.RunID = sc.Meta.RunID
	rec.ItemID = sc.Meta.ItemID
	rec.Replica = sc.Meta.Replica
	var writeErr error
	if sc.native != nil {
		writeErr = sc.nativeWrite(rec)
	} else {
		writeErr = sc.sw.Write(rec)
	}
	switch err := writeErr; {
	case err == nil:
		sc.records.Add(1)
	case errors.Is(err, ErrDiskPaused):
		// paused: skip silently (guard already logged once)
	default:
		sc.log.Error("capture: write record", "session", sc.SessionID, "err", err)
	}
}

// reconcileDrops folds the source's cumulative drop count into the current
// segment's accounting as a delta.
func (sc *SessionCapture) reconcileDrops() {
	if s, ok := sc.src.(interface{ KernelOverruns() uint64 }); ok && sc.native != nil {
		sc.native.loss.Kernel = s.KernelOverruns()
	}
	total := sc.src.Drops()
	if total > sc.lastDrops {
		if sc.native != nil {
			sc.native.loss.Queue += total - sc.lastDrops
		} else {
			sc.sw.AddDropped(total - sc.lastDrops)
		}
		sc.lastDrops = total
	}
}

// Stop ends capture: it closes the source (stopping kernel capture and tearing
// down any nftables/NFLOG state), waits for the loop to drain, finalizes the
// last segment, and returns a Summary.
func (sc *SessionCapture) Stop() (Summary, error) {
	sc.stopOnce.Do(func() {
		if sc.release != nil {
			defer sc.release()
		}
		sc.stopErr = sc.src.Close()
		<-sc.done
		sc.reconcileDrops()
		if sc.native != nil {
			if sc.stopErr != nil {
				sc.native.loss.Unknown = true
			}
			sc.stopErr = errors.Join(sc.stopErr, sc.native.finish(time.Now()))
			sc.stopSum = Summary{Records: int(sc.records.Load()), Dropped: sc.lastDrops, Segments: len(sc.native.refs)}
			return
		}
		if err := sc.sw.Close(); err != nil {
			sc.stopErr = errors.Join(sc.stopErr, err)
			return // do not seal an incomplete segment list
		}
		record := buildSessionManifest(sc.SessionID, sc.Meta, time.Now(), sc.sw.Manifest().Entries())
		sc.stopSum = Summary{
			Records:  int(sc.records.Load()),
			Dropped:  sc.lastDrops,
			Segments: len(record.SegmentSHA256s),
		}
		sc.stopErr = errors.Join(sc.stopErr, WriteSessionManifest(sc.sw.dir, record))
	})
	return sc.stopSum, sc.stopErr
}

// resolveDataDirMachineDir is a convenience for callers that want the evidence
// dir without a Controller (e.g. verification tooling in later tasks).
func EvidenceMachineDir(dataDir, machine string) string {
	return filepath.Join(dataDir, EvidenceDirName, machine)
}

// ensure the evidence dir exists early (used by the agent at boot).
func EnsureEvidenceDir(dataDir, machine string) (string, error) {
	dir := EvidenceMachineDir(dataDir, machine)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return "", fmt.Errorf("capture: evidence dir: %w", err)
	}
	return dir, nil
}
