package agent

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"sync"
	"time"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/capture"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/channel"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/config"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/monitor"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/probe"
)

// sendTimeout bounds one write to the channel so a half-dead connection cannot
// stall the flush loop; the batch stays buffered and is retried.
const sendTimeout = 10 * time.Second

// MonitorConfig configures a Monitor (the monitor-agent role).
type MonitorConfig struct {
	// MachineID is this agent's id (the CN of its certificate).
	MachineID string
	// ListenAddr is the channel listen address (default ":7443").
	ListenAddr string
	// TLS is the listener's TLS config (pki.ServerTLSConfig). Required.
	TLS *tls.Config
	// FlushInterval is how often probe results are sent to the main server;
	// it is clamped to 1-3 s (monitor.Flusher). Zero means the 1 s default.
	FlushInterval time.Duration
	// MaxBuffered is the absolute memory ceiling on results the server has not
	// confirmed (a safety net: reaching it stalls the monitor, see
	// MaxUnackedAge). Zero means monitor.DefaultMaxBuffered.
	MaxBuffered int
	// MaxUnackedAge is the delivery time cap: when the oldest result the main
	// server has not acknowledged is older than this the monitor stops probing
	// and reports itself stalled. Zero means monitor.DefaultMaxUnackedAge (10
	// minutes).
	MaxUnackedAge time.Duration
	// AckTimeout bounds the wait for the server's ack of one batch before it is
	// re-sent. Zero means monitor.DefaultAckTimeout.
	AckTimeout time.Duration
	// Probers replaces or adds probers for their types (the four built-in
	// probers are always registered first). Mostly for tests.
	Probers []probe.Prober
	// ServiceController handles service-control envelopes (default: systemctl/launchctl).
	ServiceController ServiceController
	// Reflectors overrides the public-IP reflector URLs (empty selects
	// capture.DefaultReflectors).
	Reflectors []string
	// AgentVersion overrides internal/version.Version (tests).
	AgentVersion string
	// Update configures push-triggered self-updates (mostly for tests).
	Update UpdateOptions
	// Logger defaults to slog.Default().
	Logger *slog.Logger
}

// Monitor is a running monitor agent: it listens for the main server on the
// mTLS channel (server_dial, like the worker), runs the probe engine for the
// targets the server pushes (mon-config), and flushes the results to the server
// every 1 s by default (mon-data, clamped to 1-3 s). Each batch is kept until the
// server acknowledges that it persisted it (mon-data-ack, checksum-verified);
// while the channel is down or the server cannot persist, results stay buffered
// and go out, oldest first, when it returns. If the oldest unconfirmed result
// gets older than the 10-minute
// delivery cap the monitor stops probing and reports itself stalled (mon-state)
// until the backlog is confirmed; it resumes by itself then. A monitor agent has
// no shell, no executor and no evidence capture.
type Monitor struct {
	cfg      MonitorConfig
	log      *slog.Logger
	ln       *channel.Listener
	eng      *probe.Engine
	fl       *monitor.Flusher
	pipCache *capture.PublicIPCache
	pip      *publicIPReporter
	nip      *netInfoReporter
	upd      *agentUpdater

	mu   sync.Mutex
	base context.Context // lifetime context, set by Run
	svc  ServiceController

	cfgMu   sync.Mutex   // serialises config apply against stall/resume
	wanted  probe.Config // the config the server pushed (applied unless stalled)
	stalled bool
}

// NewMonitor validates cfg and binds the channel listener.
func NewMonitor(cfg MonitorConfig) (*Monitor, error) {
	if cfg.MachineID == "" {
		return nil, errors.New("agent: machine id is required")
	}
	if cfg.TLS == nil {
		return nil, errors.New("agent: a TLS config is required")
	}
	if cfg.ListenAddr == "" {
		cfg.ListenAddr = fmt.Sprintf(":%d", config.DefaultChannelPort)
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	svc := cfg.ServiceController
	if svc == nil {
		svc = defaultServiceController()
	}
	m := &Monitor{cfg: cfg, log: cfg.Logger, base: context.Background(), svc: svc}
	m.fl = monitor.NewFlusher(m.send, monitor.FlusherOptions{
		Interval: cfg.FlushInterval, MaxBuffered: cfg.MaxBuffered,
		MaxUnackedAge: cfg.MaxUnackedAge, AckTimeout: cfg.AckTimeout, OnState: m.onFlushState,
	})
	m.eng = probe.NewEngine(m.fl.Add)
	for _, p := range cfg.Probers {
		m.eng.Register(p)
	}
	m.pipCache = capture.NewPublicIPCache(capture.NewReflector(cfg.Reflectors), 0)
	m.pip = newPublicIPReporter(serviceSenderFunc(m.send), cfg.Logger, m.baseCtx)
	m.pip.bind(m.pipCache)
	m.nip = newNetInfoReporter(serviceSenderFunc(m.send), cfg.Logger)
	m.upd = newAgentUpdater("", cfg.AgentVersion, cfg.Logger, serviceSenderFunc(m.send), m.baseCtx, m.serviceController, cfg.Update)
	ln, err := channel.Listen(channel.ListenerConfig{
		Addr:      cfg.ListenAddr,
		TLS:       cfg.TLS,
		MachineID: cfg.MachineID,
		Handler:   m.handle,
		OnConnect: m.onConnect,
	})
	if err != nil {
		return nil, err
	}
	m.ln = ln
	return m, nil
}

// MonitorFromConfig builds a Monitor from the agent section of the config
// file: the pinned CA and this machine's certificate and key are read from the
// files the onboarding flow wrote. A monitor agent needs no data directory and
// no root.
func MonitorFromConfig(ac config.AgentConfig, log *slog.Logger) (*Monitor, error) {
	if ac.MachineID == "" {
		return nil, errors.New("agent: machine_id is not set in the agent config")
	}
	if ac.ConnectMode == config.ConnectModeAgentDial {
		return nil, errors.New("agent: connect_mode agent_dial is not supported yet (only server_dial)")
	}
	tlsCfg, err := LoadTLS(ac.CAFile, ac.CertFile, ac.KeyFile)
	if err != nil {
		return nil, err
	}
	return NewMonitor(MonitorConfig{
		MachineID:  ac.MachineID,
		ListenAddr: ac.ListenAddrOrDefault(),
		TLS:        tlsCfg,
		Reflectors: ac.Capture.Reflectors,
		Update:     UpdateOptions{HTTPClient: loadUpdateHTTPClient(ac.CAFile, ac.CertFile, ac.KeyFile)},
		Logger:     log,
	})
}

// Addr is the bound channel address (useful with port 0).
func (m *Monitor) Addr() net.Addr { return m.ln.Addr() }

// Connected reports whether the main server is connected and verified.
func (m *Monitor) Connected() bool { return m.ln.Peer() != "" }

// Pending is the number of probe results buffered and not yet sent.
func (m *Monitor) Pending() int { return m.fl.Pending() }

// Dropped is the number of results discarded by the absolute memory ceiling
// (zero in normal operation: the delivery time cap stops probing first).
func (m *Monitor) Dropped() uint64 { return m.fl.Dropped() }

// Stalled reports whether probing is stopped because the main server has not
// confirmed data within the delivery cap.
func (m *Monitor) Stalled() bool {
	m.cfgMu.Lock()
	defer m.cfgMu.Unlock()
	return m.stalled
}

// Config is the probe configuration the server pushed (it is the one running
// unless the monitor is stalled).
func (m *Monitor) Config() probe.Config {
	m.cfgMu.Lock()
	defer m.cfgMu.Unlock()
	return m.wanted
}

// applyConfig records the pushed config and applies it unless stalled.
func (m *Monitor) applyConfig(cfg probe.Config) {
	m.cfgMu.Lock()
	defer m.cfgMu.Unlock()
	m.wanted = cfg
	if !m.stalled {
		m.eng.Apply(cfg) // idempotent: unchanged targets keep their loops
	}
}

// onFlushState is the flusher's OnState: stop probing when delivery stalled,
// resume when the backlog is confirmed, and tell the server either way.
func (m *Monitor) onFlushState(st monitor.State) {
	m.cfgMu.Lock()
	m.stalled = st.Stalled
	if st.Stalled {
		m.eng.Apply(probe.Config{})
	} else {
		m.eng.Apply(m.wanted)
	}
	m.cfgMu.Unlock()
	if st.Stalled {
		m.log.Error("monitor stalled: probing stopped, the main server has not confirmed data", "component", "fleet-agent",
			"reason", st.Reason, "pending", st.Pending, "oldest", st.Oldest)
	} else {
		m.log.Info("monitor delivery recovered: probing resumed", "component", "fleet-agent")
	}
	m.reportState(m.baseCtx())
}

// reportState sends the delivery state (mon-state) to the server; a failure is
// fine, onConnect re-sends it.
func (m *Monitor) reportState(ctx context.Context) {
	st := m.fl.Stalled()
	p := channel.MonStatePayload{Stalled: st.Stalled, Since: st.Since, Reason: st.Reason, Pending: st.Pending, OldestAt: st.Oldest, At: time.Now()}
	env, err := channel.NewEnvelope(channel.TypeMonState, "mon-state", p)
	if err == nil {
		err = m.send(ctx, env)
	}
	if err != nil {
		m.log.Debug("report monitor state", "component", "fleet-agent", "err", err)
	}
}

// Run probes and flushes until ctx is cancelled, serving the channel the whole
// time, then returns once everything has stopped.
func (m *Monitor) Run(ctx context.Context) error {
	m.mu.Lock()
	m.base = ctx
	m.mu.Unlock()

	m.pipCache.Start(ctx)
	m.upd.start(ctx)
	defer func() {
		m.pipCache.Stop()
		m.pip.unbind()
	}()

	var wg sync.WaitGroup
	wg.Add(3)
	go func() { defer wg.Done(); m.nip.run(ctx) }()
	go func() { defer wg.Done(); m.eng.Run(ctx) }()
	go func() { defer wg.Done(); m.fl.Run(ctx) }()
	err := m.ln.Serve(ctx)
	// Serve only returns on ctx cancellation or a listener failure; stop the
	// probe and flush loops either way.
	if ctx.Err() == nil {
		m.log.Error("monitor channel listener failed; probing continues until shutdown", "component", "fleet-agent", "err", err)
		<-ctx.Done()
	}
	wg.Wait()
	return err
}

func (m *Monitor) baseCtx() context.Context {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.base
}

// send is the flusher's SendFunc: one envelope to the main server, bounded in
// time. While no server is connected it fails with channel.ErrNotConnected and
// the flusher keeps the batch.
func (m *Monitor) send(ctx context.Context, env channel.Envelope) error {
	ctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()
	return m.ln.Send(ctx, env)
}

// onConnect runs when the main server's connection is established: it asks for
// the configuration (the server answers with a mon-config message).
func (m *Monitor) onConnect(peer string) {
	m.log.Info("main server connected", "component", "fleet-agent", "peer", peer)
	env, err := channel.NewEnvelope(channel.TypeConfigReq, "config", nil)
	if err == nil {
		err = m.send(m.baseCtx(), env)
	}
	if err != nil {
		m.log.Warn("request config", "component", "fleet-agent", "err", err)
	}
	m.fl.Reconnected() // re-send the oldest un-acked batch now
	m.reportState(m.baseCtx())
	reportAgentVersion(m.baseCtx(), serviceSenderFunc(m.send), m.log, m.cfg.AgentVersion)
	m.upd.onConnect()
	m.pip.reportOnConnect()
	m.nip.reportNow(m.baseCtx())
}

func (m *Monitor) serviceController() ServiceController {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.svc
}

// handle is the channel.Handler. A monitor agent handles mon-config,
// service-control, and public-ip-refresh; it has no executor, so run and
// friends are ignored.
func (m *Monitor) handle(ctx context.Context, env channel.Envelope) {
	switch env.Type {
	case channel.TypeServiceControl:
		handleServiceControl(ctx, m.log, serviceSenderFunc(m.send), m.serviceController(), env)
		return
	case channel.TypePublicIPRefresh:
		m.pip.handleRefresh()
		return
	case channel.TypeAgentUpdate, channel.TypeAgentUpdateChunk:
		m.upd.handleEnvelope(ctx, env)
		return
	case channel.TypeMonDataAck:
		var ack channel.MonDataAckPayload
		if err := json.Unmarshal(env.Payload, &ack); err != nil {
			m.log.Warn("bad mon-data-ack", "component", "fleet-agent", "err", err)
			return
		}
		m.fl.HandleAck(ack)
		return
	case channel.TypeMonConfig:
	default:
		m.log.Debug("ignoring envelope a monitor agent does not handle", "component", "fleet-agent", "type", env.Type)
		return
	}
	cfg, err := monitor.DecodeConfig(env)
	if err == nil {
		m.applyConfig(cfg)
		m.log.Info("monitor config applied", "component", "fleet-agent", "targets", len(cfg.Targets))
	} else {
		m.log.Warn("monitor config rejected", "component", "fleet-agent", "err", err)
	}
	ack := channel.ConfigAckPayload{OK: err == nil}
	if err != nil {
		ack.Error = err.Error()
	}
	out, nerr := channel.NewEnvelope(channel.TypeConfigAck, env.ID, ack)
	if nerr == nil {
		nerr = m.send(ctx, out)
	}
	if nerr != nil {
		m.log.Warn("send config ack", "component", "fleet-agent", "err", nerr)
	}
}
