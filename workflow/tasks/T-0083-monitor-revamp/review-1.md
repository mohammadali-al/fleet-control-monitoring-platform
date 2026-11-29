# T-0083 monitor-revamp: design for review (phase 1, no code written)

Status: DESIGN ONLY. Nothing in `internal/`, `web/` or the bundle was changed. Decisions that need a
supervisor answer are collected in section 6; each has a stated default so the build can proceed on "approved".

## 0. What the code does today (grounding)

- `monitor.Jobs` holds many jobs. `Create(spec, agentID)` binds ALL of one job's targets to ONE agent and refuses
  a duplicate `(ip, origin)` (`ErrDuplicate`), a busy agent (`ErrAgentBusy`, T-0080) and more than
  `MaxTargetsPerAgent=10` targets (`ErrNoCapacity`). `Job.Targets` is `[]AssignedTarget{Agent, Target}`.
- Target ids are `<jobID>/icmp`, `/tcp`, `/http/<n>`, `/dns`. They contain no agent, so the same job pushed to
  two agents yields the same target ids on both. That is fine: ingest stamps `Agent` from the verified channel
  peer, so `(agent, target)` is already unique.
- Storage and the live buffer are ALREADY keyed by agent and probe type. VictoriaMetrics samples carry labels
  `agent, target, type, history_key` (`store.go` `Write`). `fleet.Series` keys lines by `(agent, target)` and each
  `SeriesData` carries `agent, target, history_key, type` (`fleet/series.go`). `/api/monitor/history` returns one
  series per `(agent, target, type)` unless `aggregate=mean`. So series keying is a front-end grouping change
  plus small shape additions, NOT a storage change.
- The "blended line" the brief complains about is purely front-end: `groupOf()` (`MonitorPage.jsx:207`) and
  the history `groupLabelFor` collapse series to "All monitors" / machine / target, and both charts bin to a
  40/60-bin median on a `viewBox 0 0 200 60` SVG with `preserveAspectRatio="none"`. That SVG has no Y axis at
  all and cannot draw undistorted glyphs.
- `useMonitor.js` keeps only `{t, ms, ok}` per point and DROPS `status`/`error`, although `/api/monitor/live`
  and `/ws/monitor` send them (`fleet.Point`). Hover status needs them kept.
- HTTP `OK = status < 400` (`probe/http.go:79`); for `!OK` the live buffer and the store both write `ms = 0`
  (`series.go`, `store.go`). So a 4xx/5xx response has no stored latency (see section 3.5 for the consequence).

## 1. Backend model change

### 1.1 Single active monitor job (system-wide lock)

New in `internal/monitor/jobs.go`:

```go
var ErrMonitorActive = errors.New("monitor: a monitor job is already active")

// ActiveJobError mirrors project.ActiveTestError: it names the job holding the lock.
type ActiveJobError struct{ Active Job }
func (e *ActiveJobError) Error() string { /* "monitor: a monitor job is already active: mj-0003 (<label>)" */ }
func (e *ActiveJobError) Unwrap() error { return ErrMonitorActive }
```

- Enforced in ONE place: `Jobs.Create`, inside `j.mu.Lock()`, before any other state check:
  `if len(j.byID) > 0 { return Job{}, &ActiveJobError{Active: <lowest-id job>} }`. Atomic with the commit, so
  two concurrent POSTs cannot both pass (same property as the single-active-test lock in `project.BeginStart`).
- Added helper `func (j *Jobs) Active() (Job, bool)` (lowest id; used by panel and project code).
- The lock is released only by `Delete` (existing). A job's life is unchanged: "lives until deleted".
- Loading a legacy `jobs.json` with MORE than one job must not fail (today's `OpenJobs` only rejects duplicate
  history keys). The extras stay listed and deletable; `Create` is refused until none remain. No format-version
  bump (see 1.2).
- Removed framing: `MaxTargetsPerAgent`, its check in `Create`/`AddPath`, the `ErrDuplicate` check (subsumed by the
  lock; the var stays declared). `ErrAgentBusy` and `ErrNoCapacity` are no longer returned by anything. The
  identifiers stay DECLARED (marked deprecated) only because `internal/panel/project.go:119-120` references them
  and that file is outside `touches` (see decision D1). `ErrNoMonitorAgent` is kept (no agents selected / none online).
- HTTP mapping (`panel/monitor.go` `monitorStatus`): `ErrMonitorActive` -> 409. Response body for this error is
  `{"error": "...", "active_job": {id, label, ip, origin, agents[]}}` (same shape idea as the project-test
  `active_test` body).

### 1.2 Job shape: one target, probe types, a LIST of agents

```go
type Job struct {
    ... existing fields ...
    Agents  []string         `json:"agents"`   // NEW: ordered, de-duplicated monitor agent ids
    Targets []AssignedTarget `json:"targets"`  // unchanged type: the (agent x target) expansion
}
func (j *Jobs) Create(spec Spec, agentIDs []string) (Job, error)   // was agentID string
```

- `Create`: trim/de-dupe `agentIDs` preserving order; empty -> `ErrNoMonitorAgent`. The job still has exactly one
  `(ip, origin)` target identity. `initialTargets(job)` is computed once and then emitted for EVERY agent:
  `for _, a := range agents { for _, t := range targets { Targets = append(Targets, AssignedTarget{a, t}) } }`.
  Each agent therefore probes the same single target with the same probe types.
- Why keep `[]AssignedTarget` instead of `Targets []probe.Target` + `Agents`: no on-disk migration (format version 1
  stays readable both ways), `ConfigFor(agent)` and every existing consumer of `job.targets[].agent/.target`
  (config table, interval editor) keep working. `Agents` is also persisted; on load, if absent it is derived from
  the distinct `Targets[].Agent` (legacy single-agent jobs).
- Per-agent exclusivity dropped: delete `agentJobLocked` use in `Create`. `AgentLoad()` stays as an informational
  count (used by the panel agent tables) but no longer gates anything.
- `ConfigFor(agent)` needs no change (it filters `at.Agent == agent`). `PushMonitorConfigs` already pushes to every
  connected monitor, so every selected agent receives its config; unselected agents get an empty target list.
- `AddPath(id, path)`: adds the new HTTP target for every agent in `job.Agents` (was: the one bound agent); the
  10-target cap is removed. (No route exposes it today; kept consistent.)
- `SetTargetInterval(jobID, targetID, d)`: now updates EVERY `AssignedTarget` whose `Target.ID == targetID`
  (previously first match), because the same target id exists once per agent.
- Ingest, `HistoryKeyFor`, `Settings`, flush cadence: untouched.

### 1.3 `POST /api/monitor/jobs`

Old: `{url, ip, agent, paths, probe_types, dns_name, dns_server, interval_ms}`.
New: `{url, ip, agents: ["mon1","mon2"], paths, probe_types, dns_name, dns_server, interval_ms}`.

- `agents` is required, non-empty. Legacy `agent: "mon1"` is still accepted and treated as `agents:["mon1"]`
  (keeps scripts/tests working). If both are given, `agents` wins.
- Each id is validated exactly as today (exists, role monitor, not removed, `StateOnline`); the first failure
  returns 400 naming that agent; nothing is created on any failure (all-or-nothing).
- Success: 201 `{job}` where `job.agents` lists them. Active job exists: 409 `{error, active_job}`.
- `GET /api/monitor/config`: agents entries lose `max`; `busy`/`job_id` now mean "assigned to the active job" (not
  exclusivity); add top-level `active_job_id` (empty string when none). The form no longer filters agents by
  "free": every ONLINE monitor agent is selectable.
- `GET /api/monitor/live`: keep `jobs` (now 0 or 1 entries, more only for legacy files) and ADD
  `job` = the active job `{id, label, ip, origin, key, probe_types, agents}` or `null`, so the page does not infer
  the target from the series.
- `POST /api/monitor/jobs/{id}/delete` and `/interval`: unchanged apart from the interval fan-out above.

### 1.4 Project-test coupling (`internal/fleet/project.go`)

Today: attach by `MonitorJobID`; else with `CreateMonitor`, `Jobs.Find(ip, origin)` attaches or
`createTestMonitorJob` picks the FIRST free online monitor agent (`ErrAgentBusy` when none free) and creates a
single-agent job. Reconciled rules (start/stop flow, locking order and rollback untouched):

1. Explicit `MonitorJobID` (request or stored on the test): attach, as now. With one job system-wide this can only
   be the active job. Unchanged code path.
2. `CreateMonitor`:
   - If `Jobs.Find(plan.Target.IP, plan.Target.Origin)` hits -> attach (`Mode: attached`), as now.
   - Else if ANY job is active (necessarily a different target) -> refuse with `*monitor.ActiveJobError`
     BEFORE `BeginStart` is called (today the busy check happens after the test lock is taken and relies on
     rollback; checking early is strictly safer and keeps the test `planned`). The error text tells the operator to
     delete the active monitor job or run a test with the same target.
   - Else create ONE job across the chosen agents: new optional field
     `StartProjectTestRequest.MonitorAgents []string`; empty means ALL online monitor agents (sorted).
     No online monitor agent -> `monitor.ErrNoMonitorAgent`. `createTestMonitorJob` loses its "busy" map and
     `ErrAgentBusy`; it calls `jobs.Create(spec, agents)`. Interval override loop unchanged (now fans out per 1.2).
3. `rollback()` (delete the job we created, `RollbackStart`) is unchanged and still correct.
4. `StopProjectTest` / `syncProjectTestFromRun` are not touched. A job created by a test keeps living after the
   test ends (as today), so a LATER test for a DIFFERENT target is refused until the operator deletes it (decision
   D2 offers auto-release instead).
5. Tests to update (test files are free for the `server` group): `internal/fleet/project_test.go:197-223` now
   expects `monitor.ErrMonitorActive` (not `ErrAgentBusy`) for the different-target case; panel
   `monitor_test.go:222-228` ("busy agent" -> second create is 409 with `active_job`).

## 2. Series keying (read/shape only)

Key = `(agent, probe type)`; the table below is what the page receives. Nothing about write path, labels,
retention, flush or the VictoriaMetrics schema changes.

| Source | Today | Change |
|---|---|---|
| Live snapshot `series[]` | `{agent,target,history_key,type,points[{t,ms,ok,status,error,loss}]}` | none (shape already right). Front-end `useMonitor.js` must keep `status`/`error`/`loss` per point (it drops them now) in both `loadLive` and the WS handler. |
| `/ws/monitor` points | same fields | none |
| `/api/monitor/history` | one series per `(agent,target,type)` when no `aggregate` | none required. The page stops using `histGroupMode` and never sends `aggregate=mean`. Tiny backend tidy: `sortHistorySeries` adds `Type` to its tiebreak so series order is deterministic (`store.go`). |
| Chart key in the page | colour cycle per merged/machine/target group | `seriesKey = agent + "\0" + type` (+ `target` only to separate extra HTTP paths, see 6/D4). Colour index = position of `agent` in the sorted union of `job.agents` and agents seen; style = `type`. |
| Failed / non-2xx in History | `ok` metric already fetched as a second request | add a third request for metric `status` only when type filter is `''` or `http`, to mark non-2xx. |

Caveat to state honestly: `queryMatrix` evaluates the bare selector at each `step`, i.e. it samples the last value
at the step boundary (it is not a mean, despite the `mergeHistorySeriesMean` name). At coarse zoom a short outage
between two steps can be missed by the `ok` series and so by the markers. Recommended small read-side fix inside
`touches` (decision D3): optional `HistoryQuery.Agg` (`last` default | `min` | `max`) that wraps the selector as
`min_over_time(sel[step])` for `ok` and `max_over_time(sel[step])` for `status`; storage untouched.

## 3. Chart (Live AND History)

### 3.1 Library decision: bundle Chart.js locally (NOT extend the SVG)

Choice: **Chart.js 4.4.4, vendored at `web/assets/vendor/chartjs/chart.umd.min.js` (+ `LICENSE.md`, MIT)**, loaded
lazily like xterm (`src/lib/xterm.js` precedent: a `loadScript('/assets/vendor/...')` helper, exposes `window.Chart`).
Fully offline: no CDN, no network at runtime or at build time for the page (the file is fetched once while building,
see 3.7). It is the same library and version as the reference app; the reference copy's SHA-256 is
`b38076762f7363bc9e912b68b8e034826798db5df26bb61f000ec2e7a3137bc7` (205,749 bytes) and the vendored file will be
checked against the `chart.js@4.4.4` npm tarball.

Trade-off:

| | Chart.js (chosen) | Extend current SVG |
|---|---|---|
| Axes with units + title, tick formatting | built in (`scales.y.title`, `ticks.callback`) | must re-implement; the current SVG has no axes and uses `preserveAspectRatio="none"`, so I would have to rebuild both charts on a measured (ResizeObserver) pixel SVG first |
| Nearest-point hover with full detail | built in (`interaction: nearest`, `external` tooltip) | hand-written hit-testing across N series |
| Per-point glyphs (`crossRot` x, `rectRot` diamond) | built in `pointStyle` | doable but distorted today by non-uniform scaling |
| Dash styles | `borderDash` | `strokeDasharray` (already there) |
| Cost | +205 KB vendored file, lazy-loaded only on the Monitor page; `app.js` size unchanged; one more third-party asset to keep current | zero new asset, but roughly 400+ lines of new chart plumbing, twice (Live + History), with high regression risk to brush/zoom |
| Risk | command overlay and History brush are DOM layers positioned by % of plot width; must be re-aligned to Chart.js `chartArea` (solved in 3.6) | none for those |

Decision rationale: the brief asks for exactly the things Chart.js gives for free and the SVG lacks (real axes,
glyph markers, nearest-point hover). The two things we must preserve (command overlay, History brush) are plain DOM
and can be aligned to `chartArea`. The file is MIT, small, already used in the reference, and vendoring follows
the existing xterm precedent, so it is within the brief's "only if bundled locally" condition.

### 3.2 Encoding (both charts)

- ONE line dataset per `(agent, probe type)`. **Colour = agent. Line style = probe type**:
  HTTP(S) solid, TCP dashed `[8,4]`, ICMP dotted `[2,4]`, DNS dash-dot `[8,3,2,3]` (DNS only if present; same
  mapping code, per the brief's "keep DNS working").
- Agent palette: 8 stable colours that avoid red and amber (reserved for failed/non-2xx):
  dark theme `#22d3ee #34d399 #60a5fa #a78bfa #f472b6 #a3e635 #2dd4bf #f4f4f0`; light theme darker equivalents
  of the same hues. Defined as `--agent-1..8` in `components.css` (the existing `--series-*` tokens in
  `tokens.css` are 5 and include red, and `tokens.css` is outside `touches`). Chart.js reads them via
  `getComputedStyle` and rebuilds on theme change (`useTheme`). Assignment is by sorted agent id so a colour never
  jumps when data arrives. More than 8 agents wraps with an index-based lightness shift; the tooltip and legend
  always name the agent, so colour is never the only channel (also line style + text; a11y per the WCAG
  "not colour alone" principle that the referenced ui-ux-pro-max skill also stresses; that repo is a general
  style-intelligence skill and has no chart-specific spec I could lift).
- Lines draw raw points (no more 40/60-bin median), `spanGaps:false`, `animation:false`, `parsing:false`,
  `normalized:true`, line `borderWidth 1.5`, `pointRadius 0` (radius 3 on hover). If a series exceeds ~2000
  points in view, thin by min/max bucket in the page (Live 5-min window at 300 ms is the worst case). History data is
  already step-reduced to ~168 buckets/series by the existing `stepSecForRange`.

### 3.3 Legend, top-right

DOM legend (not Chart.js's canvas legend) in the figure header, right-aligned beside the caption, wrapping on
narrow screens. Three small keys:

1. **Agents**: colour swatch + agent id (only agents that have data in view, plus job agents with none yet,
   greyed). 
2. **Probes**: a short line sample in neutral text colour drawn solid / dashed / dotted + label HTTP / TCP / ICMP
   (+ DNS). 
3. **Markers**: red `✕ failed`, amber `◆ non-2xx`.

Each agent and each probe entry is a `<button aria-pressed>` that toggles that agent / probe type on or off
(rebuilds the datasets). The existing bottom `.legend` blocks are removed from both charts.

### 3.4 Hover detail

Chart.js `interaction: { mode: 'nearest', axis: 'xy', intersect: false }`, tooltip disabled and an `external`
callback feeds the existing page `HoverTip` (so the terminal skin and keyboard/`Esc` behaviour are reused). A faint
vertical crosshair plugin follows the pointer. Tooltip lines:

```
14:03:22.481                       (History: 2026-11-29 14:03:22 for aggregated points)
mon-2 · HTTP
132.4 ms
status: success | non-2xx (302) | non-2xx (503) | failed (timeout)
```

History tooltips also show `Availability` for the bucket when the `ok` series is loaded. For the Live chart the
tooltip footer keeps today's GAP-22 content (commands running in that interval, per-interval archived packets),
computed from the existing 12-column logic, so no information is lost when the 12 hover-column strip is removed.

### 3.5 Axes, markers

- **Y axis**: `beginAtZero`, ticks formatted with units (`v + ' ms'`, `suggestedMax` by data with 15 % headroom),
  title "Response time (ms)". For the History metric switcher the title/units follow the metric: Availability (%),
  Packet loss (%), HTTP status code; `ok`/`loss` values are scaled x100. 
- **X axis**: `type:'linear'` on epoch ms (no date adapter dependency; same trick as the reference), tick callback
  formats time: Live `HH:MM:SS`, History `fmtHistAxis` (date or time by span), `maxTicksLimit ~6`, no rotation.
  Axis title "Time". Live keeps the `now`-anchored window (`min=now-win`, `max=now`; `paused` freezes it).
- **Markers**, drawn as two shared datasets (points carry `{agent, probe, status, error}`; filtered by the legend
  toggles):
  - `✕` (`crossRot`, danger red) at the baseline (y=0) = a failed probe with no HTTP response (timeout, refused,
    DNS fail, ICMP loss, TCP fail).
  - `◆` (`rectRot`, amber) = an HTTP response whose status is not 2xx. 3xx is `ok` and is drawn ON the line at its
    real latency; 4xx/5xx is `!ok` and the store holds `ms = 0` for it, so its `◆` sits at the baseline next to
    (not replacing) any `✕`. Real latency of an erroring response cannot be shown without changing what ingest
    stores, which the brief puts out of scope; I will note this in the tooltip ("latency not recorded").
  - The line is broken (a `null` point) at a failed probe, so an outage shows as a gap plus `✕`, not a dive to 0.
- **Command overlay**: kept as is (`.ovl` row of `ovl__mark` buttons under the plot, Live only). To align with
  Chart.js's inner plot area it gets the same left/right inset as `chartArea`: the Y scale is given a FIXED width
  via `scales.y.afterFit = (s) => { s.width = 56; }` and `layout.padding.right = 8`, and `.ovl`/`.zoom__axis`
  get the matching CSS custom-properties (`--plot-inset-l: 56px; --plot-inset-r: 8px`). The old bottom
  `.zoom__axis` tick row is dropped because the chart now has its own time axis.

### 3.6 History-specific behaviour preserved

The semantic zoom (brush drag, wheel, double-click zoom-in, re-query with finer `step`, zoom stack, segments strip,
series detail table) is untouched in `useMonitorHistory.js`. In the page, the plot's pointer handlers currently
compute `frac = (clientX - rect.left) / rect.width`; they switch to
`(clientX - rect.left - chartArea.left) / chartArea.width` (read from the live chart instance via a ref) and the
brush rectangle is positioned in pixels inside the inset. The group-mode select (`merged/target/series`) is
removed; the History chart is always per `(agent, probe)`. The accessible data tables below each chart stay and
are keyed the same way (a `Probe` column already exists in the History table).

### 3.7 Build / assets

- New vendored files: `web/assets/vendor/chartjs/chart.umd.min.js`, `.../LICENSE.md`. Embedded automatically
  (`web/embed.go` embeds `assets/` recursively); no CSP script restriction found in `internal/`.
- `web/package.json` / `build.mjs` are NOT touched (Chart.js is not an npm dependency of the bundle, same as xterm).
- Rebuild with `web/build.sh` (esbuild; `node_modules` is absent in this worktree, so the build phase runs
  `npm ci` first; the only effect is the refreshed `web/assets/dist/app.{js,css}` and `web/dist/index.html`).

## 4. Front-end plan (non-chart parts)

- Job form (`MonitorPage.jsx` ~`:2396-2570`, `handleCreateJob` `:642`): replace the single `<select id="j-agent">`
  with a checkbox list (multi-select) of ONLINE monitor agents with a "Select all online" shortcut; payload sends
  `agents: [...]`; submit disabled while none selected. When `config.active_job_id` is set the whole form is
  replaced by a notice "A monitor job is already active (<label>). Delete it to create another." with the job's
  agents and a link/scroll to the Delete action, and the server 409 is shown if raced. The "Extra paths" field is
  removed (D4); `ip`, `url`, probe-type checkboxes, interval and DNS fields stay.
- Probe config tab job table: the "Agent" column lists all `job.agents`; frequency editor unchanged.
- Live tab: the `Per machine / Per target / merged` radio group (`view`) is removed (every view is now per
  agent+probe). The Target `<select>` is shown only when more than one job exists (legacy file).
  KPI cards (Availability / Median / Last result / Probe types) stay but are computed per the visible
  (non-toggled-off) series; a probe-type filter is now handled by the legend toggles, so a filtered-out ICMP no
  longer drags availability (the original complaint).
- `useMonitor.js`: keep `status`, `error`, `loss` per point; expose `liveSnapshot.job`; `createJob` payload passthrough.
  `useMonitorHistory.js`: also fetch `status` metric (see section 2), expose `statusSeries`.

## 5. Exact files for the build phase

Inside current `touches`:
- `internal/monitor/jobs.go` (lock, `ActiveJobError`, `Create(spec, []string)`, `Agents`, `Active()`, fan-out
  `AddPath`/`SetTargetInterval`, drop cap/exclusivity, tolerate legacy multi-job load)
- `internal/monitor/jobs_test.go` (rewrite the cap/exclusivity cases; add single-job lock, concurrent-create race,
  multi-agent create, legacy load, interval fan-out)
- `internal/monitor/store.go` (+ `store_test.go`): deterministic series order; optional `Agg` (D3)
- `internal/panel/monitor.go` (+ `monitor_test.go`): `agents` payload (+ legacy `agent`), 409 `active_job` body,
  config `active_job_id`, live `job`, `monitorStatus`
- `internal/fleet/project.go` (+ `project_test.go`): coupling rules in 1.4
- `web/src/pages/MonitorPage.jsx`, `web/src/hooks/useMonitor.js`, `web/src/hooks/useMonitorHistory.js`
- `web/assets/css/components.css` (`--agent-1..8`, legend, inset vars, remove obsolete swatch rules only if unused)
- `web/assets/vendor/chartjs/**` (new), `web/assets/dist/app.js`, `web/assets/dist/app.css`
- New free files: `web/src/lib/chartjs.js` (lazy loader, `window.Chart`), `web/src/lib/monitorChart.js`
  (palette, dash map, dataset builders, markers plugin, crosshair plugin) to keep `MonitorPage.jsx` (already 2.6k lines)
  from growing further. `web/dist/index.html` is regenerated by the build.

Outside current `touches` (need approval, see D1): `internal/panel/project.go` (one extra `errors.Is` in the 409
list at `:119-120`, and optional `monitor_agents` request field at `:165-170`).

## 6. Decisions for the supervisor (default applies if you just say "approved")

- **D1 (touches):** add `internal/panel/project.go`. Default: yes. Without it, a project-test start refused by the
  new lock would fall through to HTTP 500 instead of 409, so the fallback would be to make `ActiveJobError` also
  unwrap to the already-mapped `ErrDuplicate` (works but is a hack), and there is no way to pick agents from the API
  (always "all online").
- **D2 (test-created job lifetime):** default = keep today's behaviour (a job created by a test persists), so a
  later test with a different target is refused with a clear message until the job is deleted. Alternative: delete a
  `Mode: created` job when its test finishes (history is kept on delete), which keeps tests self-contained but stops
  live monitoring right after a test.
- **D3 (history marker accuracy):** default = add optional `Agg` (`min`/`max_over_time`) so coarse zoom does not miss
  a failure between steps. Alternative: accept step-sampled markers and document it.
- **D4 (multiple HTTP paths):** the key "one line per (agent, probe)" collides if a job has several HTTP paths.
  Default = the new form takes ONE url (origin + path) so each probe type is one target; the API still accepts
  `paths`, and extra paths are drawn as extra lines of the same agent colour/style with the path shown in the
  tooltip (rare edge case, not styled further).
- **D5 (default agents on project-test create):** default = all online monitor agents. Alternative: first N / one.

## 7. Verification plan (build phase)

`gofmt`, `go vet ./...`, `go build ./...`, `scripts/test.sh server` including new tests: second `Create` ->
`ErrMonitorActive` / 409 with `active_job`; 8 concurrent `Create`s admit exactly one; multi-agent create yields
`len(job.Agents)==n`, `len(job.Targets)==n*targetsPerAgent`, and `ConfigFor(a)` returns the same target ids for each
selected agent and none for others; delete frees the lock; legacy 2-job file loads and refuses create;
project-test start/stop with attach, create-across-agents, different-target refusal and rollback; ingest unchanged.
Then `web/build.sh`, and a `check-app` pass on Monitor Live + History + Probe config (single-job refusal, multi-agent
create, legend, hover, axes, markers, overlay alignment, light/dark theme).
