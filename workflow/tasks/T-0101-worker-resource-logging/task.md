---
id: T-0101
title: worker-resource-logging
state: ready            # draft | ready | running | blocked | review | changes | merged | closed
touches: [internal/agent/resource.go, internal/channel/envelope.go, internal/fleet/fleet.go, internal/fleet/observe.go, internal/monitor/store.go]
tests: [agent, server]
after: []
shares: {}
model: {claude: "sonnet high"}
operator_check: "Each worker's CPU, memory, load and egress are now SAMPLED every 2 seconds (was 15s) and PERSISTED to VictoriaMetrics, so the panel/Grafana can show a worker's resource history over time (not just the current live value). Egress is recorded as cumulative byte counters (not a computed Mbps rate), per physical NIC only. Nothing about per-command attribution changes here."
---

## Why

Workers already sample machine **CPU%, Mem%, LoadPerCPU, EgressMbps** and report them, but the value is
**in-memory only and never persisted** (`internal/fleet/fleet.go:187-188` — "latest live machine-level
resource telemetry … in-memory only, not persisted to the registry"). So there is **no history**: the panel
can show the current number but you cannot look back at "what was this worker's CPU/RAM/egress while a command
ran last night." The evidence-timeline/prune design (`workflow/design/evidence-timeline-and-prune.md` §8) calls
for persisting this telemetry, surfacing **egress**, and sampling faster. This task does the **backend** half:
persist the samples to the existing time-series store and raise the rate to **2s**. (The panel egress *display*
is a separate front-end task; per-command cgroup profiling is a separate task after T-0100.)

## What to build

**Backend only (agent sampler + control payload + server persist to VictoriaMetrics). No frontend.**

1. **Sample every 2s.** Change `resourceReportInterval` from 15s to **2s** (`internal/agent/resource.go:15`).
   Round 2 confirmed this is fine (~45 MB/day @ 100 workers; VM handles it) — do NOT make the interval adaptive
   (a changing interval breaks `rate()` windows and makes gaps look like outages).

2. **Report cumulative counters, not just computed rates** (round-2 rule: store counters, derive rates at query
   time). Extend `channel.ResourceStatePayload` (`internal/channel/envelope.go:282`) with **cumulative** fields
   alongside the existing gauges (keep the gauges for back-compat; new fields are backward-tolerant):
   - `egress_bytes_total` — summed cumulative TX bytes of **physical NICs only** (exclude `lo`, `veth*`, and
     netns interfaces, else double-count); the sampler already reads interface byte counters to compute
     `EgressMbps` (`internal/watchdog/metrics.go`, `MachineMetrics.EgressMbps` `:23`) — expose the raw
     cumulative bytes it is already reading.
   - `cpu_usec_total` — cumulative CPU busy microseconds (the sampler already reads `/proc/stat` busy/total to
     compute `CPUPercent`) — expose the cumulative busy value.
   - (Mem%/Load stay gauges — they are instantaneous by nature.)
   Populate them in `sendResourceState` (`internal/agent/resource.go:73`).

3. **Persist on the server.** When the server records a resource sample (`recordResourceState`
   `internal/fleet/fleet.go:2096`), in addition to the in-memory `ResourceState`, **write the sample to the
   persistent time-series store** (`monitor.HistoryStore`, built in `internal/fleet/observe.go:79-90` as
   `Observe.Store`; `Sink.Write([]Sample)` → VictoriaMetrics `/api/v1/import`, `internal/monitor/store.go:227`).
   - Thread the `HistoryStore` into the resource-recording path (it currently lives in `Observe`, the manager
     records in-memory only — wire them).
   - Define resource metric names (e.g. `fleet_worker_cpu_usec_total`, `fleet_worker_egress_bytes_total`,
     `fleet_worker_mem_percent`, `fleet_worker_load_per_cpu`) with a single **`agent`** label.
   - **NEVER** add a `session_id`/`command_id` label (unbounded cardinality — §3 pitfalls). Machine-level only.
   - If `Observe.Store` is nil (VM not configured), persistence is a no-op; keep the in-memory path working.

4. **Long-term retention note (document, don't build):** VM downsampling is Enterprise-only; the OSS plan is a
   short-retention raw instance + a `vmagent` stream-aggregation instance for 1-min aggregates (§8). Leave a
   one-line comment pointing at the design note; the aggregation topology is an ops/deploy concern, not this
   task's code.

## Out of scope

- **Panel display of egress / resource history** — front-end (separate task; the API already serializes
  `ResourceState` incl. `EgressMbps` via `MachineInfo.Resource`, `internal/fleet/fleet.go:933`, so the display
  is a frontend render, which per project rule a doer does two-phase with the reference repo — not here).
- **Per-command cgroup resource profiling** (sampling a command's session cgroup, min/avg/peak into the session
  manifest) — separate task, **after T-0100**. This task passes machine-level only (the sampler already does;
  do not start passing a session root here).
- An `agent_upload_bytes_total` egress counter for the agent's own pcap uploads — note as future (needs the
  pull path); do not build now.
- `vmagent`/deploy topology, Grafana dashboards, retention tuning.
- Changing probe metrics or the existing monitor sample schema.

## Done means

- Worker samples/report every **2s**; `resourceReportInterval == 2s`.
- `ResourceStatePayload` carries `egress_bytes_total` and `cpu_usec_total` cumulative counters (physical NICs
  only for egress); existing gauges still sent; old peers tolerate the new fields.
- Server persists each resource sample to the `HistoryStore` with an `agent` label and **no** session/command
  label; in-memory live value still updates; nil store = safe no-op.
- `scripts/test.sh agent` and `scripts/test.sh server` pass; new tests cover: interval is 2s, payload counters
  populated and monotonic across two samples, server writes the expected series to a fake `Sink`, and nil-store
  no-op. `scripts/build.sh` reproducible. No real data dirs; no live VM — use a fake/in-memory `Sink`.

## Facts this brief relies on

- In-memory-only telemetry: `internal/fleet/fleet.go:187-188` (comment), `:189-195` (`ResourceState`:
  CPUPercent/MemPercent/LoadPerCPU/EgressMbps/At), `:2096` (`recordResourceState`), `:933` (`in.Resource =
  m.resourceState(mc.ID)`), `:2082` (`resourceState`).
- Agent sampler: `internal/agent/resource.go:15` (`resourceReportInterval = 15 * time.Second`), `:19`
  (`startResourceMonitor` ticker), `:54` (`sampleAndReportResource`, passes `nil` = machine-only), `:73`
  (`sendResourceState` builds the payload).
- Payload: `internal/channel/envelope.go:282` (`ResourceStatePayload`). Channel type `TypeResourceState`
  dispatched at `internal/fleet/fleet.go:664-665`.
- Machine metrics source: `internal/watchdog/metrics.go:18` (`MachineMetrics`, incl. `EgressMbps :23`),
  cumulative cpu usec read in `Sample` (`:215+`), per-cgroup/interface reads nearby.
- Persistent store: `internal/monitor/store.go:118-123` (`HistoryStore` = `Sink` + `HistoryReader`), `:227`
  (`VMStore.Write` → `/api/v1/import` `:308`), `:143` (`MultiSink.Write`). Built in
  `internal/fleet/observe.go:79-90` (`Observe.Store`, nil when VM not configured).
- Cardinality pitfall (no session_id in labels) and counters-not-rates: design note §3, §8.

## Notes for the doer

- The subtle part is **wiring the `HistoryStore` into the resource path** — today the manager only keeps the
  value in memory; the store lives in `Observe`. Thread it cleanly; don't duplicate a second VM client.
- Keep **machine-level only**. Resist adding any per-command/session dimension here — that is a different task
  and the wrong place (TSDB cardinality). Egress must exclude `lo`/`veth`/netns interfaces.
- Prefer exposing the **cumulative** values the sampler already reads over inventing new rate math.
- Read `workflow/rules/enforced.md` and `AGENTS.md` first. New files are free; stay within `touches` for edits.
  `evidence/`/real-data dirs are off-limits (D-0002); tests use fakes/fixtures only.
