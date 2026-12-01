---
id: T-0101
title: worker-resource-logging
state: merged            # draft | ready | running | blocked | review | changes | merged | closed
touches: [internal/agent/resource.go, internal/channel/envelope.go, internal/fleet/fleet.go, internal/fleet/observe.go, internal/monitor/store.go, internal/watchdog/metrics.go]
tests: [agent, server]
after: []
shares: {}
model: {claude: "sonnet high"}
operator_check: "Each worker's CPU, memory, load and egress are now SAMPLED every 2 seconds (was 15s) and PERSISTED to VictoriaMetrics, so the panel/Grafana can show a worker's resource history over time (not just the current live value). Egress and CPU are also recorded as cumulative counters (egress_bytes_total in bytes over non-loopback interfaces, cpu_busy_jiffies_total in jiffies) so rates are derived at query time. Nothing about per-command attribution changes here."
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
   time). This needs **two** cumulative values exposed from the sampler (`internal/watchdog/metrics.go`, now in
   `touches`) onto `MachineMetrics` (`:18`), then carried on `channel.ResourceStatePayload`
   (`internal/channel/envelope.go:282`) alongside the existing gauges (keep gauges for back-compat; new fields
   are backward-tolerant):
   - `cpu_busy_jiffies_total` — cumulative CPU **busy jiffies** (NOT microseconds). The machine CPU comes from
     `/proc/stat` as jiffies: `Sample` already parses `tot, idle` and computes `CPUPercent` from deltas
     (`internal/watchdog/metrics.go:236-238`). Expose the cumulative **busy = tot − idle** (a monotonic
     counter; VM `rate()` handles jiffies fine). Do not convert units — just expose and document "jiffies
     (USER_HZ)".
   - `egress_bytes_total` — cumulative TX bytes. `Sample` already calls `linkTxBytes()` (returns cumulative
     `tx`) and keeps it in `s.prevTx` to compute `EgressMbps` (`internal/watchdog/metrics.go:268-275`). Expose
     that `tx` as the counter. ⚠ Honesty: `linkTxBytes` sums **all non-loopback** interfaces (`lo` excluded,
     but NOT `veth`/bridges — `internal/watchdog/metrics_linux.go:38-44`). Do **not** rewrite interface
     filtering in this task; expose what it sums and **document the limitation** (may include veth/bridge
     egress) as a known caveat / future refinement. (metrics_linux.go is NOT in touches — don't change it.)
   - (Mem%/Load stay gauges — instantaneous by nature.)
   Carry both new fields in `sendResourceState` (`internal/agent/resource.go:73`).

3. **Persist on the server — via a NEW resource-write path, not the probe `Sink`.** The existing
   `VMStore.Write([]monitor.Sample)` (`internal/monitor/store.go:227`) is **probe-only**: `monitor.Sample`
   carries a probe `Result` and the series are hard-coded probe metrics with `agent`/`target`/`type` labels —
   it cannot represent resource series, and `monitor.Sample`/`ingest.go` are **out of scope** (do not change
   them). Instead:
   - **Add a dedicated method on `*VMStore`** (e.g. `WriteResource(ctx, agent string, at time.Time, metrics ...)`)
     that builds VM import lines with `__name__` = the resource metric and **only an `agent` label**, and POSTs
     them to the same `/api/v1/import` endpoint (reuse the encode/post tail of `Write`, `:300-321`). This lives
     in `store.go` (in touches).
   - Expose it through a **small new interface** (e.g. `ResourceSink { WriteResource(...) error }`) that
     `*VMStore` satisfies, so `Observe` (`internal/fleet/observe.go`) can hand it to the manager. `Observe.Store`
     is built at `:79-90`.
   - **Wire it into `recordResourceState`** (`internal/fleet/fleet.go:2096`): after updating the in-memory
     `ResourceState`, call the resource sink (if non-nil) to persist. The manager currently has no store
     reference — thread one in from `Observe`.
   - Metric names (counters + gauges), single **`agent`** label: `fleet_worker_cpu_busy_jiffies_total`,
     `fleet_worker_egress_bytes_total` (counters), `fleet_worker_mem_percent`, `fleet_worker_load_per_cpu`,
     `fleet_worker_cpu_percent` (gauges).
   - **NEVER** add a `session_id`/`command_id` label (unbounded cardinality — §3 pitfalls). Machine-level only.
   - If the resource sink is nil (VM not configured), persistence is a no-op; keep the in-memory path working.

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
- `ResourceStatePayload` carries `egress_bytes_total` and `cpu_busy_jiffies_total` cumulative counters
  (egress = all non-loopback interfaces, limitation documented); existing gauges still sent; old peers tolerate
  the new fields.
- Server persists each resource sample via the new `WriteResource` path with an `agent` label and **no**
  session/command label; probe `Sink`/`monitor.Sample` untouched; in-memory live value still updates; nil
  resource-sink = safe no-op.
- `scripts/test.sh agent` and `scripts/test.sh server` pass; new tests cover: interval is 2s, payload counters
  populated and monotonic across two samples, server calls the resource sink with the expected series (fake
  `ResourceSink`), and nil-sink no-op. `scripts/build.sh` reproducible. No real data dirs; no live VM — use a
  fake/in-memory resource sink.

## Facts this brief relies on

- In-memory-only telemetry: `internal/fleet/fleet.go:187-188` (comment), `:189-195` (`ResourceState`:
  CPUPercent/MemPercent/LoadPerCPU/EgressMbps/At), `:2096` (`recordResourceState`), `:933` (`in.Resource =
  m.resourceState(mc.ID)`), `:2082` (`resourceState`).
- Agent sampler: `internal/agent/resource.go:15` (`resourceReportInterval = 15 * time.Second`), `:19`
  (`startResourceMonitor` ticker), `:54` (`sampleAndReportResource`, passes `nil` = machine-only), `:73`
  (`sendResourceState` builds the payload).
- Payload: `internal/channel/envelope.go:282` (`ResourceStatePayload`). Channel type `TypeResourceState`
  dispatched at `internal/fleet/fleet.go:664-665`.
- Machine metrics source: `internal/watchdog/metrics.go:18` (`MachineMetrics`, incl. `EgressMbps :23`). `Sample`
  (`:217`) parses `/proc/stat` jiffies `tot,idle` and computes `CPUPercent` from deltas (`:236-238`), and reads
  cumulative `tx` via `linkTxBytes()` for `EgressMbps` (`:268-275`). `linkTxBytes` sums all non-loopback links
  (`internal/watchdog/metrics_linux.go:38-44`, `parseLinkTx` `:47`). Cumulative busy jiffies = `tot-idle`.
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
