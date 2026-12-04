// Package channel is the persistent mTLS WebSocket between the main server and
// an agent. This first cut covers the connection, the envelope, the hello
// handshake and ping/pong, in the default server_dial direction (the agent
// listens, the main server dials). Real message types ride on top later.
package channel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/coder/websocket"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/config"
)

// Built-in envelope types.
const (
	TypeHello    = "hello"
	TypeHelloAck = "hello-ack"
	TypePing     = "ping"
	TypePong     = "pong"
)

// Command-execution envelope types (payload shapes live in internal/exec).
// The envelope ID of each is the session_id it belongs to.
const (
	TypeRun       = "run"       // server -> agent: start a one-shot or PTY session
	TypeState     = "state"     // agent -> server: lifecycle (running, refused)
	TypeChunk     = "chunk"     // agent -> server: command output
	TypeInput     = "input"     // server -> agent: PTY input bytes
	TypeExit      = "exit"      // agent -> server: session ended (code, duration)
	TypeResize    = "resize"    // server -> agent: PTY window size
	TypeTerminate = "terminate" // server -> agent: end a session
	TypeConfirm   = "confirm"   // server -> agent: dangerous-command confirmation token
)

// Evidence-sync envelope types (payload shapes live in internal/evidence). Pull
// and idle push share one protocol: the agent's manifest is either requested
// (pull) or offered unprompted (push); either way the main server then diffs it
// against its archive and requests byte ranges of the segments it lacks.
const (
	TypeEvManifestReq = "ev-manifest-req" // server -> agent: send me your manifest
	TypeEvManifest    = "ev-manifest"     // agent -> server: manifest (reply to a request, or an idle-push offer)
	TypeEvRange       = "ev-range"        // server -> agent: send bytes of one segment from an offset
	TypeEvChunk       = "ev-chunk"        // agent -> server: a slice of a segment (last one is flagged)
	TypeEvVerify      = "ev-verify"       // server -> agent: the segment verified (or was rejected)
	TypeQueueState    = "queue-state"     // server -> agent: whether the server FIFO queue is empty (QueueStatePayload)
)

// QueueStatePayload reports whether the main server's per-machine command FIFO
// queue is empty (§7.2 idle-push gate).
type QueueStatePayload struct {
	Empty bool `json:"empty"`
}

// Monitor envelope types (payload shapes live in internal/probe and
// internal/monitor). Monitor data is a separate path from evidence: it never
// rides the ev-* types.
const (
	TypeMonConfig = "mon-config" // server -> monitor agent: probe targets, frequency, timeouts
	TypeMonData   = "mon-data"   // monitor agent -> server: a flushed batch of probe results

	// TypeMonDataAck is the server's reply to one mon-data batch (MonDataAckPayload). The
	// server sends it only after the batch is verified and durably persisted (or
	// to reject it); the agent keeps the batch until a matching ack arrives.
	// A peer that does not know this type ignores it (no worse than before).
	TypeMonDataAck = "mon-data-ack" // server -> monitor agent: batch persisted (OK) or rejected
	// TypeMonState reports the monitor agent's delivery health (MonStatePayload):
	// whether it stopped probing because it could not deliver for too long.
	TypeMonState = "mon-state" // monitor agent -> server: delivery state (stalled or healthy)
)

// MonDataAckPayload is the payload of a mon-data-ack envelope. Seq, Session and
// Sum echo the batch it answers; the agent drops the batch only when all three
// match what it sent and OK is true. OK=false is a NAK: the batch was NOT
// persisted (checksum mismatch, store write failure) and must be re-sent.
// Duplicate marks an OK ack for a batch the server had already persisted.
type MonDataAckPayload struct {
	Seq       uint64 `json:"seq"`
	Session   string `json:"session,omitempty"`
	Sum       string `json:"sum,omitempty"`
	OK        bool   `json:"ok"`
	Duplicate bool   `json:"duplicate,omitempty"`
	Error     string `json:"error,omitempty"`
}

// MonStatePayload is the payload of a mon-state envelope.
type MonStatePayload struct {
	// Stalled is true while the agent has stopped probing because the oldest
	// un-acked sample is older than the delivery cap (or the buffer ceiling hit).
	Stalled bool `json:"stalled"`
	// Since is when the stall began; Reason says why.
	Since  time.Time `json:"since,omitempty"`
	Reason string    `json:"reason,omitempty"`
	// Pending is the number of results held un-acked; OldestAt is the capture
	// time of the oldest of them (zero when none).
	Pending  int       `json:"pending"`
	OldestAt time.Time `json:"oldest_at,omitempty"`
	At       time.Time `json:"at"`
}

// Config-push envelope types. The main server owns configuration and pushes it
// to an agent over the channel: the agent asks for it when a connection is
// established (config-req), the server answers with a config message, and the
// agent applies it and acknowledges (config-ack). The same pattern later carries
// watchdog policy (§11.6) and monitor configuration (§8.1); config is the
// worker-agent flavour (gate secret, capture settings) and is extended by
// adding optional sections to ConfigPayload.
const (
	TypeConfigReq = "config-req" // agent -> server: I just connected, push my config
	TypeConfig    = "config"     // server -> agent: configuration to apply (ConfigPayload)
	TypeConfigAck = "config-ack" // agent -> server: applied, or why not (ConfigAckPayload)
)

// ConfigPayload is the payload of a config envelope (server -> agent). Every
// section is optional: an absent section leaves the agent's current setting
// as it is, so a push may carry only what changed. Applying a payload is
// idempotent; the server re-sends it on every connection.
type ConfigPayload struct {
	// GateSecret is the dangerous-command confirmation secret: the agent
	// verifies the tokens the main server mints with it (exec.Gate). It is a
	// secret: it is held in memory only and never logged.
	GateSecret string `json:"gate_secret,omitempty"`
	// Capture is the per-node evidence-capture configuration.
	Capture *config.CaptureConfig `json:"capture,omitempty"`
}

// String and LogValue keep the gate secret out of logs and error messages.
func (p ConfigPayload) String() string {
	return fmt.Sprintf("ConfigPayload{gate_secret:%s capture:%v}", redacted(p.GateSecret), p.Capture != nil)
}

// LogValue implements slog.LogValuer.
func (p ConfigPayload) LogValue() slog.Value {
	return slog.GroupValue(slog.String("gate_secret", redacted(p.GateSecret)), slog.Bool("capture", p.Capture != nil))
}

func redacted(s string) string {
	if s == "" {
		return "unset"
	}
	return "[redacted]"
}

// ConfigAckPayload is the payload of a config-ack envelope (agent -> server).
type ConfigAckPayload struct {
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

// Watchdog envelope types (architecture 11.6; payload semantics live in
// internal/watchdog). The server pushes a version-stamped YAML policy profile;
// the agent validates it, applies it live, and acknowledges. A profile that
// fails validation is refused and the last-known one keeps running.
const (
	TypePolicy     = "policy"      // server -> agent: a policy profile (PolicyPayload)
	TypePolicyAck  = "policy-ack"  // agent -> server: applied, or why not (PolicyAckPayload)
	TypeWatchdogEv = "watchdog-ev" // agent -> server: a watchdog event to notify the panel (WatchdogEventPayload)
	// TypeWatchdogReset is the operator's counter reset (panel button): the
	// agent clears the daily restart/reboot counters, the alert-only latch and
	// the ladder stage of its watchdog. Cooldowns are kept. The payload is
	// empty; the watchdog answers with a counters-reset watchdog-ev.
	TypeWatchdogReset = "watchdog-reset" // server -> agent
)

// Service-control envelope types (server -> agent, handled by both worker and
// monitor runtimes independently of the command executor).
const (
	TypeServiceControl       = "service-control"        // server -> agent: stop | start | status | reboot (ServiceControlPayload)
	TypeServiceControlResult = "service-control-result" // agent -> server: result of service-control (ServiceControlResultPayload)
)

// Service-control actions.
const (
	ServiceActionStop   = "stop"
	ServiceActionStart  = "start"
	ServiceActionStatus = "status"
	// ServiceActionReboot reboots the agent's whole HOST (not just the agent
	// service). The agent acknowledges first (OK, State "rebooting") and runs the
	// host command a moment later. An agent that does not know the action replies
	// with an "unknown service-control action" error through the default branch.
	ServiceActionReboot = "reboot"
)

// ServiceControlPayload is the payload of a service-control envelope (server -> agent).
type ServiceControlPayload struct {
	Action string `json:"action"` // stop | start | status | reboot
}

// ServiceControlResultPayload is the payload of a service-control-result envelope (agent -> server).
type ServiceControlResultPayload struct {
	Action string `json:"action"`
	OK     bool   `json:"ok"`
	State  string `json:"state,omitempty"`
	Error  string `json:"error,omitempty"`
}

// PolicyPayload is the payload of a policy envelope (server -> agent).
type PolicyPayload struct {
	// Version is the profile's version stamp; it must match the "version" key
	// inside YAML. Informational for logs and the ack.
	Version int `json:"version"`
	// YAML is the policy profile text.
	YAML string `json:"yaml"`
}

// PolicyAckPayload is the payload of a policy-ack envelope (agent -> server).
type PolicyAckPayload struct {
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
	// Version is the profile version now in force on the agent.
	Version int `json:"version"`
}

// WatchdogEventPayload is the payload of a watchdog-ev envelope (agent ->
// server): breach, action, alert-only and similar notifications.
type WatchdogEventPayload struct {
	Time   time.Time `json:"time"`
	Kind   string    `json:"kind"`
	Scope  string    `json:"scope,omitempty"`
	Metric string    `json:"metric,omitempty"`
	Value  float64   `json:"value,omitempty"`
	Target string    `json:"target,omitempty"`
	Step   string    `json:"step,omitempty"`
	Detail string    `json:"detail,omitempty"`
}

// Public-IP envelope types (architecture §6.4). Unknown types are ignored by
// older peers, so adding these is backward-tolerant.
const (
	TypePublicIP        = "public-ip"         // agent -> server: reflector-resolved public IP (PublicIPPayload)
	TypePublicIPRefresh = "public-ip-refresh" // server -> agent: trigger immediate reflector refresh
)

// PublicIPPayload is the payload of a public-ip envelope (agent -> server).
type PublicIPPayload struct {
	IP        string    `json:"ip"`
	At        time.Time `json:"at"`
	Confirmed bool      `json:"confirmed,omitempty"`
}

// Net-info envelope (agent -> server): the agent's primary private IP, i.e. the
// source IP of the default route. Unknown types are ignored by older peers.
const (
	TypeNetInfo = "net-info" // NetInfoPayload
)

// NetInfoPayload is the payload of a net-info envelope (agent -> server).
type NetInfoPayload struct {
	PrimaryPrivateIP string    `json:"primary_private_ip"`
	At               time.Time `json:"at"`
}

// Disk-state envelope types (architecture §6.5). Unknown types are ignored by
// older peers, so adding this is backward-tolerant.
const (
	TypeDiskState = "disk-state" // agent -> server: disk usage and 80%/90% guard state (DiskStatePayload)
)

// DiskStatePayload is the payload of a disk-state envelope (agent -> server).
type DiskStatePayload struct {
	Status     string    `json:"status"` // ok | warn | critical
	TotalBytes uint64    `json:"total_bytes"`
	FreeBytes  uint64    `json:"free_bytes"`
	UsedPct    float64   `json:"used_percent,omitempty"`
	WarnAt     int       `json:"warn_at,omitempty"`
	PauseAt    int       `json:"pause_at,omitempty"`
	At         time.Time `json:"at"`
}

// Resource-state envelope types. Unknown types are ignored by older peers, so
// adding this is backward-tolerant.
const (
	TypeResourceState = "resource-state" // agent -> server: live machine CPU, memory, load, and egress (ResourceStatePayload)
)

// ResourceStatePayload is the payload of a resource-state envelope (agent -> server).
type ResourceStatePayload struct {
	CPUBusyJiffiesTotal uint64 `json:"cpu_busy_jiffies_total,omitempty"` // busy jiffies (USER_HZ)
	// All non-loopback interfaces, including possible veth/bridge egress.
	EgressBytesTotal uint64    `json:"egress_bytes_total,omitempty"`
	CPUPercent       float64   `json:"cpu_percent"`
	MemPercent       float64   `json:"mem_percent"`
	LoadPerCPU       float64   `json:"load_per_cpu"`
	EgressMbps       float64   `json:"egress_mbps,omitempty"`
	At               time.Time `json:"at"`
}

// Maneuver execution envelope types (GAP-12 §4.9, GAP-04 §4.3). Unknown types
// are ignored by older peers, so adding these is backward-tolerant.
const (
	TypeManeuverPrepare = "maneuver-prepare" // server -> agent: full materialized plan + future start T
	TypeManeuverAck     = "maneuver-ack"     // agent -> server: ready | missed | rejected
	TypeManeuverCommit  = "maneuver-commit"  // server -> agent: commit start at T (after all ACKs)
	TypeManeuverAbort   = "maneuver-abort"   // server -> agent: abort/stop prepared or running maneuver
	TypeManeuverStatus  = "maneuver-status"  // agent -> server: live progress, rejoin, or completion status
)

// ManeuverAckPayload status values.
const (
	ManeuverAckReady    = "ready"
	ManeuverAckMissed   = "missed"
	ManeuverAckRejected = "rejected"
)

// ManeuverPlanItem is one materialized timeline item inside ManeuverPreparePayload.
type ManeuverPlanItem struct {
	ItemID       string `json:"item_id"`
	BaselineID   string `json:"baseline_id"`
	Name         string `json:"name,omitempty"`
	Command      string `json:"command"`
	ConfirmToken string `json:"confirm_token,omitempty"`
	StartSec     int    `json:"start_sec"`
	DurationSec  int    `json:"duration_sec"`
	Replicas     int    `json:"replicas"`
}

// String redacts ConfirmToken from logs and formatted output.
func (p ManeuverPlanItem) String() string {
	return fmt.Sprintf("ManeuverPlanItem{id:%s baseline:%s start:%ds dur:%ds replicas:%d token:%s}",
		p.ItemID, p.BaselineID, p.StartSec, p.DurationSec, p.Replicas, redacted(p.ConfirmToken))
}

// ManeuverPreparePayload is the payload of maneuver-prepare (server -> agent).
type ManeuverPreparePayload struct {
	RunID        string             `json:"run_id"`
	ManeuverID   string             `json:"maneuver_id"`
	Name         string             `json:"name"`
	TargetIP     string             `json:"target_ip"`
	TargetOrigin string             `json:"target_origin,omitempty"`
	StartAt      time.Time          `json:"start_at"`
	TotalSec     int                `json:"total_sec"`
	Pattern      string             `json:"pattern"`
	Items        []ManeuverPlanItem `json:"items"`
}

// ManeuverAckPayload is the payload of maneuver-ack (agent -> server).
type ManeuverAckPayload struct {
	RunID      string    `json:"run_id"`
	Status     string    `json:"status"` // ready | missed | rejected
	Reason     string    `json:"reason,omitempty"`
	ReceivedAt time.Time `json:"received_at,omitempty"`
	StartAt    time.Time `json:"start_at,omitempty"`
}

// ManeuverCommitPayload is the payload of maneuver-commit (server -> agent).
type ManeuverCommitPayload struct {
	RunID   string    `json:"run_id"`
	StartAt time.Time `json:"start_at"`
}

// ManeuverAbortPayload is the payload of maneuver-abort (server -> agent).
type ManeuverAbortPayload struct {
	RunID  string `json:"run_id"`
	Reason string `json:"reason,omitempty"`
}

// ManeuverStatusPayload is the payload of maneuver-status (agent -> server).
type ManeuverStatusPayload struct {
	RunID          string    `json:"run_id"`
	ManeuverID     string    `json:"maneuver_id,omitempty"`
	State          string    `json:"state"` // scheduled | running | completed | stopped | missed | error
	ActiveReplicas int       `json:"active_replicas,omitempty"`
	SessionIDs     []string  `json:"session_ids,omitempty"`
	ElapsedSec     float64   `json:"elapsed_sec,omitempty"`
	Error          string    `json:"error,omitempty"`
	At             time.Time `json:"at"`
}

// Path is the URL path the agent serves the channel on.
const Path = "/v1/channel"

const (
	// maxMessageBytes caps one envelope. Bulk transfer is a separate concern.
	maxMessageBytes = 4 << 20
	// handshakeTimeout bounds the hello/hello-ack exchange.
	handshakeTimeout = 10 * time.Second
	// writeTimeout bounds a single envelope write.
	writeTimeout = 10 * time.Second
)

// Errors returned by the channel.
var (
	ErrNotConnected = errors.New("channel: not connected")
	ErrBadHandshake = errors.New("channel: bad handshake")
)

// Envelope is the one message shape on the wire.
type Envelope struct {
	Type      string          `json:"type"`
	ID        string          `json:"id,omitempty"`
	Payload   json.RawMessage `json:"payload,omitempty"`
	Binary    *BinaryChunk    `json:"-"`
	Transport Transport       `json:"-"`
}

// HelloPayload is the payload of hello (sent by the main server) and of
// hello-ack (sent by the agent): the sender's claimed machine id. Each side
// checks the claim against the id in the peer's verified certificate.
type HelloPayload struct {
	MachineID string                `json:"machine_id"`
	Evidence  *EvidenceCapabilities `json:"evidence,omitempty"`
}

// Handler receives every envelope that is not consumed by the channel itself
// (hello/hello-ack are handshake-only and ping is answered internally; pong
// is delivered so a caller can observe it).
type Handler func(ctx context.Context, env Envelope)

// NewEnvelope builds an envelope, marshalling payload (nil means no payload).
func NewEnvelope(typ, id string, payload any) (Envelope, error) {
	if typ == TypeHello || typ == TypeHelloAck {
		if h, ok := payload.(HelloPayload); ok {
			h.Evidence = capabilities()
			payload = h
		}
	}
	env := Envelope{Type: typ, ID: id}
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			return Envelope{}, fmt.Errorf("channel: marshal payload: %w", err)
		}
		env.Payload = b
	}
	return env, nil
}

// WriteEnvelope writes one envelope as a text message.
func WriteEnvelope(ctx context.Context, c *websocket.Conn, env Envelope) error {
	ctx, cancel := context.WithTimeout(ctx, writeTimeout)
	defer cancel()
	if env.Binary != nil {
		t := stateTransport(connectionState(c))
		if !t.Binary || t.Token != env.Binary.Connection {
			return errors.New("channel: binary capability/connection mismatch")
		}
		p, e := env.Binary.MarshalBinary()
		if e != nil {
			return e
		}
		return c.Write(ctx, websocket.MessageBinary, p)
	}
	p, e := json.Marshal(env)
	if e != nil {
		return e
	}
	noteHandshake(c, env, true)
	return c.Write(ctx, websocket.MessageText, p)
}

// ReadEnvelope discriminates bounded raw binary evidence from JSON control.
func ReadEnvelope(ctx context.Context, c *websocket.Conn) (Envelope, error) { return readWire(ctx, c) }

// helloID decodes the claimed machine id from a hello or hello-ack envelope.
func helloID(env Envelope) (string, error) {
	var p HelloPayload
	if err := json.Unmarshal(env.Payload, &p); err != nil {
		return "", fmt.Errorf("%w: bad %s payload: %v", ErrBadHandshake, env.Type, err)
	}
	return p.MachineID, nil
}

// readLoop reads envelopes until the connection ends, answering ping with a
// pong (same ID and payload) and passing everything else to h. It returns the
// error that ended the loop.
func readLoop(ctx context.Context, c *websocket.Conn, h Handler) error {
	defer transports.Delete(c)
	for {
		env, err := ReadEnvelope(ctx, c)
		if err != nil {
			return err
		}
		switch env.Type {
		case TypePing:
			if err := WriteEnvelope(ctx, c, Envelope{Type: TypePong, ID: env.ID, Payload: env.Payload}); err != nil {
				return err
			}
		case TypeHello, TypeHelloAck:
			// A repeated handshake mid-session is a protocol error.
			return fmt.Errorf("%w: unexpected %s after handshake", ErrBadHandshake, env.Type)
		default:
			if h != nil {
				h(ctx, env)
			}
		}
	}
}

// Agent-version and self-update envelope types. Unknown types are ignored by
// older peers, so adding these is backward-tolerant.
const (
	TypeAgentVersion        = "agent-version"          // agent -> server: running fleet-agent version and platform (AgentVersionPayload)
	TypeAgentUpdate         = "agent-update"           // server -> agent: trigger self-update (AgentUpdatePayload)
	TypeAgentUpdateResult   = "agent-update-result"    // agent -> server: progress/outcome of self-update (AgentUpdateResultPayload)
	TypeAgentUpdateChunkReq = "agent-update-chunk-req" // agent -> server: request a binary chunk over the channel (AgentUpdateChunkReqPayload)
	TypeAgentUpdateChunk    = "agent-update-chunk"     // server -> agent: binary chunk response (AgentUpdateChunkPayload)
)

// Agent-update result status values.
const (
	AgentUpdateDownloading = "downloading"
	AgentUpdateApplying    = "applying"
	AgentUpdateOK          = "ok"
	AgentUpdateFailed      = "failed"
)

// AgentVersionPayload is the payload of an agent-version envelope (agent -> server).
type AgentVersionPayload struct {
	Version string    `json:"version"`
	OS      string    `json:"os,omitempty"`
	Arch    string    `json:"arch,omitempty"`
	At      time.Time `json:"at,omitempty"`
}

// AgentUpdatePayload is the payload of an agent-update envelope (server -> agent).
type AgentUpdatePayload struct {
	TargetVersion string `json:"target_version"`
	SHA256        string `json:"sha256"`
	Size          int64  `json:"size,omitempty"`
	OS            string `json:"os,omitempty"`
	Arch          string `json:"arch,omitempty"`
	URL           string `json:"url,omitempty"`
	Method        string `json:"method,omitempty"` // "http" | "channel" (empty inferred from URL)
}

// AgentUpdateResultPayload is the payload of an agent-update-result envelope (agent -> server).
type AgentUpdateResultPayload struct {
	TargetVersion  string    `json:"target_version,omitempty"`
	CurrentVersion string    `json:"current_version,omitempty"`
	Status         string    `json:"status"` // downloading | applying | ok | failed
	Error          string    `json:"error,omitempty"`
	At             time.Time `json:"at,omitempty"`
}

// AgentUpdateChunkReqPayload requests a slice of the agent binary over the control channel.
type AgentUpdateChunkReqPayload struct {
	OS     string `json:"os"`
	Arch   string `json:"arch"`
	Offset int64  `json:"offset"`
	Length int    `json:"length,omitempty"`
}

// AgentUpdateChunkPayload returns a slice of the agent binary over the control channel.
type AgentUpdateChunkPayload struct {
	Offset int64  `json:"offset"`
	Total  int64  `json:"total"`
	SHA256 string `json:"sha256,omitempty"`
	Data   []byte `json:"data,omitempty"`
	EOF    bool   `json:"eof,omitempty"`
	Error  string `json:"error,omitempty"`
}
