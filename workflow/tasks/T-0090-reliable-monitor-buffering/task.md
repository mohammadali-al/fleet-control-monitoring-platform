---
id: T-0090
title: reliable-monitor-buffering
state: ready            # draft | ready | running | blocked | review | changes | merged | closed
touches: [internal/channel/envelope.go, internal/monitor/ingest.go, internal/monitor/ingest_test.go,
          internal/agent/monitor.go, internal/agent/monitor_test.go, internal/fleet/fleet.go,
          internal/fleet/fleet_test.go, internal/panel/monitor.go, web/src/pages/MonitorPage.jsx,
          web/assets/dist/app.js, web/assets/dist/app.css]
tests: [server]
after: []
shares: {}
model: {claude: "sonnet high"}
operator_check: "Monitor data is delivered reliably end-to-end. The monitor agent retains each probe batch until the MAIN SERVER confirms (ACK) it was persisted to the store, verified by a per-batch checksum; a transient agent/server disconnect no longer leaves blank gaps in the Live/History chart — buffered samples are re-sent and backfilled on reconnect, with no duplicate points. If the agent cannot deliver for more than 10 minutes (server/network down that long), it STOPS probing and raises a visible 'monitor stalled' state/alarm in the panel instead of silently dropping data."
---

## Why

Monitor data today is **not reliably delivered**, which is why the Live chart shows blank regions when a
monitor agent flaps (not failures — no ✕, just missing samples). The agent's flusher keeps a batch only
until the **channel send succeeds** (`internal/agent/monitor.go:198`), not until the server **persisted** it;
the server ingests a `mon-data` batch (`internal/fleet/fleet.go:601,784`) and **sends no acknowledgement**;
and the local backlog is a **count-based silent drop** (`DefaultMaxBuffered = 100_000`, oldest dropped,
`internal/monitor/ingest.go:32`). So a batch received-but-not-written, or dropped on overflow, is lost
silently. Make delivery reliable, integrity-checked, and bounded by **time** with a visible alarm — the
operator's model: buffer until confirmed delivered, never hold more than 10 minutes (a longer backlog means
a real agent/server outage, not a blip).

## What to build

**1. End-to-end ACK after persist (`internal/channel/envelope.go`, server, agent).**
- New envelope type `TypeMonDataAck` (`mon-data-ack`), server → monitor agent, carrying the batch `Seq` and
  its checksum (and an OK/err result).
- Server: after `ingestMonitorData` **successfully persists** the batch to the store, emit the ack. On a
  persist failure (or checksum mismatch), ack with failure (or NAK) so the agent re-sends — do not ack before
  the write is durable.
- Agent flusher (`internal/monitor/ingest.go`): retain each batch until a **matching ACK** (`Seq` +
  checksum) arrives; `send` success alone no longer drops it. On reconnect / ack timeout, re-send the oldest
  un-acked batch first.

**2. Per-batch checksum (consistent with evidence's SHA-256).**
- `Batch` carries a checksum (SHA-256 over the canonical-encoded results). The server verifies it before
  persisting; a mismatch is not persisted and is NAKed so the agent re-sends. The ACK echoes the checksum so
  the agent confirms integrity end-to-end.

**3. Idempotent re-sends (no double-counting).**
- Samples are keyed by `(agent, target, type, capture-timestamp)` (timestamps already stamped at capture),
  so VictoriaMetrics dedupes identical (labels + ts) writes. Server ingest also skips an already-persisted
  `Seq` from the same agent (idempotent). Verify a re-sent batch produces no duplicate points.

**4. 10-minute cap → auto-stop + visible alarm (replaces the silent count drop).**
- Bound the agent backlog by **time, not count**: if the oldest un-acked sample ages past **10 minutes**
  (server/network unreachable that long), the agent **stops probing** and raises a `monitor stalled`
  state/alarm. Surface it in the panel (the monitor agent's state / a banner), tying into T-0089's
  store-unreachable signal. Never silently drop; the 10-minute breach is the operator's "bigger problem"
  signal. (Keep a sane absolute memory ceiling as a safety net, but time is the primary rule.)

**5. Liveness unchanged.** The server→panel push stays live; this changes only the agent→server hop.

## Out of scope

- The evidence subsystem (already reliable), the probe implementations, the chart rendering, the job
  model/edit, VictoriaMetrics deployment.
- Persisting the agent buffer across an agent **process restart** (in-memory bounded buffer is acceptable;
  a small on-disk WAL is optional, not required) — decide in review-1.
- Changing the 2–3 s flush cadence or the probe frequency.

## Done means

- A batch is dropped by the agent only after a checksum-matched ACK; a persist/verify failure causes a
  re-send; a simulated disconnect+reconnect backfills the gap with no duplicates (test).
- Exceeding 10 minutes un-acked stops probing and raises a panel-visible alarm; under 10 minutes catches up
  silently and correctly.
- No regression to normal ingest, mon-config, or the single-active-job flow.
- `gofmt`/`go vet`/`go build`/`scripts/test.sh server` green (+ new tests for ack/checksum/idempotency/
  10-min-stop); bundle rebuilt if the panel surfaces the stall state.

## Facts this brief relies on

- Envelope types: `TypeMonConfig` / `TypeMonData` at `internal/channel/envelope.go:64-65` (add the ack type).
- Agent flusher + `send` (drops on channel-send success, not persist): `internal/agent/monitor.go:95,195-198`;
  `MaxBuffered` "oldest dropped first" `:35-37`.
- Flusher + `Batch{Seq, Results}` + `DefaultMaxBuffered=100_000`: `internal/monitor/ingest.go:32,38-48,148`.
- Server receives/ingests mon-data with no ack: `internal/fleet/fleet.go:601,784-794`.
- Evidence uses per-segment SHA-256 (the integrity precedent to mirror): architecture §7.1 / chapter 6.

## Notes for the doer

- **Design-first:** write `review-1.md` covering the ack protocol (new envelope type, when the server acks =
  after durable persist, NAK/timeout/re-send rules), the checksum (algorithm + what it covers), the
  idempotency guarantee (capture-ts keys + Seq skip), the 10-minute time-bounded stop + how the panel shows
  it, and the in-memory-vs-WAL buffer decision. STOP for supervisor review before coding.
- Keep it backward-compatible on the wire where reasonable (an agent/server that doesn't know the ack type
  should degrade, not crash) — call out the compatibility story in review-1.
- Panel UI language English (D-0003); coordinate with T-0089 (both surface a monitor-health signal) if that
  merges first.
