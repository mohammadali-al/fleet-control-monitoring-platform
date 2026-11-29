---
id: T-0083
title: monitor-revamp
state: merged           # draft | ready | running | blocked | review | changes | merged | closed
touches: [internal/monitor/, internal/panel/monitor.go, internal/fleet/project.go,
          web/src/pages/MonitorPage.jsx, web/src/hooks/, web/assets/css/components.css,
          web/assets/vendor/, web/assets/dist/app.js, web/assets/dist/app.css]
tests: [server]
after: []
shares: {}
model: {claude: "sonnet high"}
operator_check: "Monitor section: only ONE monitor job can be active system-wide (a second create is refused). Creating a job selects ONE target (ip, origin) + probe types AND MULTIPLE monitor agents to run it. The Live and History charts draw one line per (agent, probe type): color = agent, line-style = probe type (solid/dashed/dotted), with a top-right legend mapping colors->agents and styles->probes. Hovering shows per-point detail (agent, probe, value, time, status). The Y axis shows the response-time value with units (ms) and an axis title; the X axis is time. Monitor data is still stored only on the main server (no change to where/how it's stored)."
---

## Why

The Monitor section's live chart merges everything into one blended line (`MonitorPage.jsx` series are
colored by agent OR target OR "merged", never by probe type), so a single filtered probe type (e.g. ICMP)
silently drags blended availability down and the operator can't tell probes or agents apart. The job model
is also single-agent and allows many concurrent jobs. The operator wants a focused, legible monitor:
one active job, run by several agents, with a per-probe/per-agent chart like the reference app. Revise the
section (Live + History) accordingly.

**Reference to draw from (doer only):** `/home/bierellow/ASec/PT/Mellat/RES/uptime-monitor` — a tiny
Flask + **Chart.js** monitor: one run at a time, SSE live updates, a color-coded line with a custom
**legend**, **Y axis in response-time units with an axis title**, time-formatted X axis, failed-probe `✕`
and non-2xx `◆` markers, Chart.js **bundled locally** (offline). Take the chart quality and interactions,
not the Flask/single-file architecture.

## What to build

**Backend (`internal/monitor/`, `internal/panel/monitor.go`, `internal/fleet/project.go`):**
1. **Single active monitor job (system-wide lock).** Only one monitor job may exist/run at a time; creating
   a second is refused with a clear error (mirror the single active-test lock pattern). This replaces
   today's multi-job / one-per-`(ip,origin)` / `MaxTargetsPerAgent=10` framing.
2. **A job = ONE target (ip, origin) + probe types, run by MULTIPLE monitor agents.** `Create` and
   `POST /api/monitor/jobs` must accept a **list of agents** (not one). Each selected agent independently
   probes the same single target with the same probe types. Drop the per-agent **exclusivity**
   (`ErrAgentBusy`, T-0080) for this model — several agents share the one job. Push config to every selected
   agent.
3. **Series keyed by (agent, probe type).** The live/history read paths must expose results so the chart
   can draw one series per agent-and-probe. Do **not** change where/how monitor data is stored (agents flush
   to the main server every 2–3 s into the existing store); this is a read/shape change only.
4. **Reconcile the project-test coupling.** A project test attaches/creates a monitor job
   (`internal/fleet/project.go`). Make that path consistent with the new single-job + multi-agent model
   (attach the one active job, or create it across the chosen agents) without breaking test start/stop.

**Front-end (`MonitorPage.jsx`, hooks, css) — Live AND History tabs:**
5. **Job form:** select ONE target + probe types + **multiple** monitor agents (multi-select, replacing the
   single-agent select at `:644`). Refuse if a job is already active.
6. **Chart: one line per (agent, probe type).** **Color = agent**; **line-style = probe type**
   (solid = HTTP, dashed = TCP, dotted = ICMP, pick a clear mapping). Applies to both Live and History.
7. **Legend, top-right:** colors → agents, line-styles → probes (two small keys). 
8. **Hover** shows per-point detail: agent, probe type, value, timestamp, status (success / non-2xx / failed).
9. **Axes:** Y axis shows the response-time value **with units (ms)** and an **axis title**; X axis is time.
10. **Failed / non-2xx markers** (reference-style): a failed probe as a baseline `✕`, a non-2xx response as
    a `◆` — so an up-but-erroring target stands out. Keep the existing command overlay markers.
11. Chart.js is acceptable **only if bundled locally** (offline, under `web/assets/vendor/`); otherwise
    extend the current SVG chart. The design phase decides and justifies.

## Out of scope

- The Grafana tab, Probe-config defaults beyond what the new job form needs, evidence/worker data.
- Changing monitor-data storage, retention, or the flush cadence.
- DNS probe behavior beyond keeping it working if already present.

## Done means

- `operator_check` passes end to end: single active job enforced; multi-agent job creation; Live + History
  charts show per-(agent,probe) lines with color=agent / style=probe, a top-right legend, hover detail,
  and a units-labeled Y axis.
- No regression to monitor-data ingest, the command overlay, or project test start/stop.
- `gofmt`/`go vet`/`go build`/`scripts/test.sh server` green (+ new tests for the single-job lock and
  multi-agent create); bundle rebuilt (`web/build.sh`).

## Facts this brief relies on

- Probe types ICMP/TCP/HTTP(S): `web/src/pages/MonitorPage.jsx:22-24`; default `['icmp']` `:312`.
- Single-agent job form + payload: `:644` ("Select a monitor agent"), `:660` (`agent: jobForm.agent`).
- Chart lines colored by cycling `colorIdx`, grouped by view merged/machine/target: `:208`, `:425-427`;
  no probe-type series, no top-right legend, hover tip only `:225-238`.
- Backend job model: `internal/monitor/jobs.go` — `Job.Targets[{Target, Agent}]`, `MaxTargetsPerAgent=10`
  (`internal/monitor/jobs_test.go:256`), agent-exclusive `ErrAgentBusy` (`jobs_test.go:276-277`),
  `Create(Spec, agentID)` single agent.
- API: `POST /api/monitor/jobs {url, ip, agent, paths, interval_ms}` (`internal/panel/monitor.go:32`,
  handler `:40`), errors `ErrAgentBusy`/`ErrNoMonitorAgent` `:51`.
- Project-test attaches/creates a monitor job: `internal/fleet/project.go:218`, `:244`, `:261` (T-0066/T-0080).
- Monitor data flushes to the main server (2–3 s), stored there (VictoriaMetrics, T-0055); Live/History read
  the main server: `internal/panel/monitor.go:28-30`. Monitor agents do NOT persist probe logs.
- Reference app: `/home/bierellow/ASec/PT/Mellat/RES/uptime-monitor` (Chart.js config in
  `app/templates/index.html`: datasets, `scales.y.ticks callback v+"s"` + title, `scales.x` time ticks,
  custom `.legend`, failed `crossRot` markers; one-run-at-a-time server model).

## Notes for the doer

- **Design-first (two-phase).** This changes the job model AND the chart. Do NOT jump to code: first write a
  concise **design** to `review-1.md` in this task folder and STOP for supervisor review. It must cover:
  the new single-job + multi-agent backend shape (types, lock, API, the project-test reconciliation), the
  series keying (agent × probe), and the chart (encoding color=agent/style=probe, top-right legend, hover,
  units Y axis, failed/non-2xx markers, Chart.js-bundled vs extend-SVG with the trade-off). Only code after
  approval.
- Use the reference app above and the UI/UX reference repo
  `https://github.com/nextlevelbuilder/ui-ux-pro-max-skill` for visual design (doer, not supervisor).
- Keep the terminal/hacker panel skin; panel UI language English (D-0003).
