# T-0086 monitor-job-full-edit: design for review (phase 1, no code written)

Status: DESIGN ONLY. Nothing in `internal/`, `web/`, or the bundle was modified.

## 0. Grounding in current code

- `internal/monitor/jobs.go`:
  - `Create(spec, agentIDs)` validates IP, optional `Origin` (`NormalizeOrigin`), `ProbeTypes`, `Paths`, `DNSName`/`DNSServer`, and non-empty deduplicated `agentIDs`, enforces the single-active-job lock (`activeLocked()` -> `*ActiveJobError`), expands `initialTargets(job)` across `agents` into `Job.Targets` (`[]AssignedTarget`), and writes `jobs.json` atomically via `commitLocked`.
  - Target IDs are deterministic per job: `<jobID>/icmp`, `<jobID>/tcp`, `<jobID>/http/<n>`, `<jobID>/dns`.
  - `SetTargetInterval(jobID, targetID, interval)` updates `Target.IntervalMS` on every `AssignedTarget` matching `targetID`.
  - `ConfigFor(agent)` returns `probe.Config` with global `IntervalMS`/`TimeoutMS` and only the targets assigned to `agent` (empty slice `[]probe.Target{}` for unassigned agents).
  - `HistoryKeyFor(targetID)` extracts `jobID` before `/` and returns `job.HistoryKey`.
  - `OpenJobs` rejects two jobs in `jobs.json` sharing the same `HistoryKey`.
- `internal/probe/probe.go` & `internal/agent/monitor.go`:
  - `m.eng.Apply(cfg)` runs `reconcileLocked()`, which cancels removed target IDs, skips targets whose `Type|Address|IP|Server|Count|interval|timeout` key is unchanged (`old.key == key { continue }`), and starts fresh loops only for new/changed targets.
- `internal/fleet/fleet.go` & `internal/panel/observe.go`:
  - `observer.PushMonitorConfigs(ctx)` calls `m.PushMonitorConfigs(ctx)`, which iterates online monitor `m.nodes` (map order) and pushes `ConfigFor(n.id)` over `channel.TypeMonConfig`.
- `internal/panel/monitor.go`:
  - Routes at `:41-43`: `POST /api/monitor/jobs` (`monCreateJob` `:710`), `POST /api/monitor/jobs/{id}/delete` (`monDeleteJob` `:817`), `POST /api/monitor/jobs/{id}/interval` (`monInterval` `:837`).
  - `monCreateJob` decodes `jobBody`, validates `agents` are registered, online, non-removed monitor machines, builds `monitor.Spec`, calls `Create`, applies `b.IntervalMS` via `SetTargetInterval`, and calls `ob.PushMonitorConfigs`.
  - Note on `paths` in `monCreateJob`: `SpecFromURL(b.IP, b.URL)` sets `spec.Paths = ["/"]` when `b.URL` is a bare origin, and then `b.Paths` is appended (`:784-788`). When `b.Paths` is explicitly provided (e.g. `["/health"]` without `"/"`), appending onto `SpecFromURL`'s `["/"]` would inject an unwanted `"/"`.
- `web/src/pages/MonitorPage.jsx` & `web/src/hooks/useMonitor.js`:
  - `MonitorPage.jsx` has `jobForm` (`url, ip, interval_ms, dns_name, dns_server` — no `paths` input yet), `jobAgents`, `probeTypes`, `probeTypesCustom`, `handleCreateJob` (`:696`), `jobForm` reset (`:730`), and `handleEditInterval` (`:736` via `window.prompt`).
  - When `activeJob` is set, the create card renders `#mon-job-active` instead of `#mon-job-form` (`:2307-2316`).
  - `useEffect` at `:786-791` filters `jobAgents` against `onlineAgents`.

## 1. Backend: `Jobs.Update` & agent diff (`internal/monitor/jobs.go`)

Add `AgentDiff` and `Update`:

```go
type AgentDiff struct {
	Added   []string
	Kept    []string
	Removed []string
}

func (j *Jobs) Update(id string, spec Spec, agentIDs []string) (Job, AgentDiff, error)
```

1. **Shared validation/normalization**: Extract `normalizeJobSpec(spec Spec, agentIDs []string)` from `Create` so `Create` and `Update` enforce identical rules (`ErrIPRequired`, `ErrBadIP`, `ErrBadOrigin`, `ErrBadProbeType`, `ErrOriginRequired`, `ErrPathNeedsOrg`, `ErrBadPath`, `ErrDNSNameRequired`, `ErrBadDNSServer`, `ErrNoMonitorAgent`).
2. **In-place lookup & lock semantics**: Under `j.mu.Lock()`, look up `existing, ok := j.byID[id]` (`ErrNotFound` if missing). Do **not** check `activeLocked()` for refusal (editing the active job in place is allowed). Guard against `HistoryKey` collision with any *other* job in a legacy multi-job file (`ErrDuplicate`) so `OpenJobs` invariants hold.
3. **Preserve identity, recompute targets**:
   - Keep `ID: existing.ID` and `CreatedAt: existing.CreatedAt`.
   - Recompute `HistoryKey` from normalized `(ip, origin, dnsName)` identically to `Create`.
   - Recompute `targets := initialTargets(updated)` and remap per-target frequency overrides from `existing.Targets` (see §4.3).
   - Expand `targets` across the new `agents` into `updated.Targets`.
4. **Agent diff (`AgentDiff`)**:
   - Compare `before := existing.Agents` (falling back to `agentsOf(existing.Targets)`) against `after := agents`:
     - `Added`: in `after` and not in `before` -> present in `updated.Targets`, so `ConfigFor(a)` yields the full target list.
     - `Kept`: in both `before` and `after` -> present in `updated.Targets`, so `ConfigFor(a)` yields the updated targets (and `probe.Engine.Apply` leaves unchanged targets untouched).
     - `Removed`: in `before` and not in `after` -> absent from `updated.Targets`, so `ConfigFor(a)` yields `Targets: []probe.Target{}` (empty config, stopping probes while keeping global settings).
   - Never delete `j.byID[id]` or emit an intermediate empty state.
5. **Persist & audit**: Commit atomically via `commitLocked` and append an `"updated"` `Event` to `j.histories[updated.HistoryKey]` (detailing target/agent changes).

## 2. Backend route: `POST /api/monitor/jobs/{id}` (`internal/panel/monitor.go`)

- Register `mux.HandleFunc("POST /api/monitor/jobs/{id}", s.observed(s.monUpdateJob))` in `routesMonitor` (no conflict with existing `/delete` or `/interval` routes; `POST /api/monitor/jobs/{id}/interval` and `monDeleteJob` stay unchanged).
- Extract a shared helper `parseAndValidateJobBody(r, s.be.Machines())` used by both `monCreateJob` and `monUpdateJob`:
  - Accepts the exact `jobBody` shape (`url, ip, agents, agent, paths, probe_type, probe_types, dns_name, dns_server, interval_ms`).
  - Change `jobBody.IntervalMS` from `int` to `*int` so omitted (`nil`) vs explicit `0` (clear override) vs `>0` (set override) are distinct (`monCreateJob` behaves identically for `nil` and `0`).
  - Validates `IntervalMS` bounds (`validInterval`), non-empty `agentIDs`, and that every selected agent is registered, `RoleMonitor`, `!Removed`, and `StateOnline` (400 on first bad agent, all-or-nothing).
  - Fix `paths` precedence: if `b.Paths` contains non-empty entries, use those paths as `spec.Paths` instead of appending onto `SpecFromURL`'s default `"/"` (preserving `ErrPathNeedsOrg` if `url` is empty and `paths` is non-empty; clearing `SpecFromURL`'s auto-path when HTTP is not in `probeTypes`).
- `monUpdateJob`:
  - Reads `id := r.PathValue("id")`, runs `parseAndValidateJobBody`, calls `o.Jobs.Update(id, spec, agentIDs)`.
  - Error mapping via `monitorStatus(err)` (`404` `ErrNotFound`, `400` validation errors, `409` `ErrNoMonitorAgent`/`ErrDuplicate`; `ErrMonitorActive` is never returned).
  - If `b.IntervalMS != nil`, applies `*b.IntervalMS` across all target IDs of the updated job via `SetTargetInterval` (so `0` clears overrides and `>0` sets them; if `nil`, preserves the remapped overrides computed by `Update`).
  - Pushes configs to agents (see §4.2), logs the update + agent diff, and returns `200 OK` with `{"job": job}`.

## 3. Front-end: edit-mode form (`web/src/hooks/useMonitor.js`, `web/src/pages/MonitorPage.jsx`, `web/assets/css/components.css`)

1. **`useMonitor.js`**:
   - Add `updateJob(id, payload)` calling `POST /api/monitor/jobs/${encodeURIComponent(id)}` and on `r.ok` awaiting `Promise.all([loadConfig(), loadLive()])`. Keep `setTargetInterval` exported for compatibility.
2. **`MonitorPage.jsx` — reuse `#mon-job-form` for edit mode**:
   - Add `editingJobId` (`null` in create mode; `j.id` in edit mode) and `savingJob` state (replacing `creatingJob`).
   - Extend `jobForm` with `paths: ''` (comma-separated HTTP paths, e.g. `/, /health`), shown in `#mon-job-form` when `http` is selected (or in the form grid with a hint that leaving it blank derives from Origin/URL or defaults to `/`).
   - Change the job row's pencil button (`title="Edit job"`, `aria-label="Edit monitor job ..."`) to call `startEditJob(j)` instead of `handleEditInterval`:
     - Pre-fills `jobForm`: `url: j.origin || ''`, `ip: j.ip || ''`, `paths: (j.paths || []).join(', ')`, `interval_ms` (from uniform target override if set, else `''`), `dns_name: j.dns_name || ''`, `dns_server: j.dns_server || ''`.
     - Pre-fills `probeTypes` from `j.probe_types` (or distinct `t.target.type` from `j.targets`), setting `probeTypesCustom = true` so editing `url` does not overwrite chosen probe types.
     - Pre-fills `jobAgents` from `j.agents` (or distinct `t.agent` from `j.targets`). Note: adjust the `onlineAgents` cleanup effect (`:786-791`) or render assigned-but-offline agents visibly with an `[offline]` chip/badge rather than silently dropping them on open, so the operator sees why an agent must be unchecked or brought online before Apply.
     - Scrolls `#mon-job-form` into view and focuses `#j-url`.
   - When `editingJobId` is set:
     - Render `#mon-job-form` in place of `#mon-job-active` even when `activeJob` exists.
     - Card header reads `Edit monitor job` with a `<span className="chip chip--accent chip--mono">{editingJobId}</span>` badge (consistent with the terminal/hacker skin).
     - Highlight the row being edited subtly in the Monitor jobs table (`.is-editing` / accent border token in `components.css`).
     - Actions row renders primary **Apply** (`btn btn--primary`, `#i-check`, `disabled={savingJob || noBackend || jobAgents.length === 0}`) and secondary **Cancel** (`btn`, exits edit mode, clears `jobForm` + `editingJobId`, leaves job unchanged; `Escape` when focused inside the edit form or clicking Cancel also exits cleanly).
   - Submit (`handleSubmitJob`):
     - Parses `paths` (split by comma, trimmed, non-empty) when `probeTypes.includes('http')`.
     - In edit mode, calls `updateJob(editingJobId, payload)`, clears `editingJobId` + resets form on success, and updates `status` (`ok` banner naming the job id, agents, and probe types).
     - If `history_key` changed on apply and `history.historyKey` was pointing to the job's previous `history_key`, update `history.setHistoryKey(r.data.job.history_key)` so the History tab follows the active job seamlessly while older keys remain selectable.

## 4. Design decisions to settle

### 4.1 Target identity change (`ip` / `origin` / `dns_name` -> `history_key`)
- **Options**:
  - **A (Recommended): Allow changing target identity in place.** `Jobs.Update` recomputes `HistoryKey` under the same `job.ID`. Existing history events in `j.histories[oldKey]` and persisted VictoriaMetrics / `fleet.Series` points tagged `history_key=<oldKey>` are **preserved untouched** and simply stop receiving new points; new samples ingest under `history_key=<newKey>` (via `HistoryKeyFor`, which resolves `jobID -> job.HistoryKey`). Live chart switches immediately via `liveSnapshot.job.key`.
  - **B: Restrict edits to `paths`/`probe_types`/`agents`/`interval_ms`** and require delete+create for target changes.
- **Why A**: Matches the brief's "edit everything" and `operator_check` ("same job id, history preserved"), avoids monitoring teardown, and works naturally with `SeriesKey` and `Store` because both key series by `HistoryKey`.
- **Constraint noted (out of scope)**: If a project test is currently running and attached to this job (`t.Monitor` in `internal/fleet/project.go`), `t.Monitor.HistoryKey` was snapshotted at test start; changing `ip`/`origin` mid-test will direct subsequent samples to the new `HistoryKey` rather than updating `t.Monitor`. Do not redesign project-test coupling here.

### 4.2 Live reconfig push sequence (`add new -> update existing -> clear removed`)
- **Confirmed behavior**: Apply is a live re-push with **no stop and no teardown**. `Jobs.Update` mutates the job atomically, and on every staying agent `probe.Engine.Apply` keeps unchanged target loops running (`old.key == key { continue }`) with zero gap.
- **Push ordering detail (needs supervisor check on `touches`)**:
  - Today, `observer.PushMonitorConfigs(ctx)` (`internal/fleet/fleet.go:739`) iterates `m.nodes` in **random Go map order** and calls `pushMonitorConfig` synchronously per node. For staying agents this already gives zero gap, **but** on a 100% agent replacement (`mon1` -> `mon2`), random map order could push the empty config to `mon1` before `mon2` receives its config.
  - To guarantee the exact **added -> kept -> removed** wire sequence:
    - **Option 1 (Recommended, +2 files to `touches`)**: Add `PushMonitorConfigsOrdered(ctx context.Context, first []string)` (or pass `diff.Added`, `diff.Kept`, `diff.Removed`) on `*fleet.Manager` (`internal/fleet/fleet.go`) and `observer` (`internal/panel/observe.go`) so `monUpdateJob` pushes `Added` agents first, `Kept` agents second, and `Removed` (and any other online) agents last.
    - **Option 2 (Strictly within current `touches`)**: Call `ob.PushMonitorConfigs(ctx)` directly. Staying agents still have zero gap, while a full agent swap sends in map order.
  - Default if supervisor approves Option 1: expand `touches` by `internal/fleet/fleet.go` and `internal/panel/observe.go`; otherwise Option 2 stays strictly inside current `touches`.

### 4.3 Frequency override remapping
- Inside `Jobs.Update(id, spec, agentIDs)`:
  1. Snapshot existing non-zero `IntervalMS` overrides before recomputing targets:
     - `byID[target.ID] = target.IntervalMS` (covers `icmp`, `tcp`, `dns`, whose IDs `<jobID>/<type>` are invariant across edits).
     - `byHTTPPath[path] = target.IntervalMS` (extracted from `strings.TrimPrefix(oldTarget.Address, existing.Origin)` so if `/a` is removed and `/b` shifts from `/http/1` to `/http/0`, `/b` keeps its override).
     - Also detect if all existing targets shared one uniform `uniformMS > 0`.
  2. When building each new target `t`: assign `byHTTPPath[path]` (for HTTP, falling back to `byID[t.ID]`), `byID[t.ID]` (for ICMP/TCP/DNS), or `uniformMS` if a uniform override was active and `t` is newly added.
- In `monUpdateJob`: if `b.IntervalMS == nil` (omitted by an API caller), keep the remapped overrides; if `*b.IntervalMS == 0` (sent by the UI when the input is blank), clear all overrides to `0`; if `*b.IntervalMS > 0`, apply that override across all targets.

## 5. Exact files to change in build phase

- `internal/monitor/jobs.go` — `AgentDiff`, `Jobs.Update`, shared `normalizeJobSpec`, override remapping.
- `internal/monitor/jobs_test.go` — unit tests for `Update` (field edits, `HistoryKey` change, agent add/remove/keep diff + `ConfigFor`, override remapping, validation errors, `ID`/`CreatedAt` preserved).
- `internal/panel/monitor.go` — `POST /api/monitor/jobs/{id}`, `monUpdateJob`, shared `parseAndValidateJobBody`, `*int` `IntervalMS`, `paths` fix.
- `internal/panel/monitor_test.go` — HTTP/integration tests for `POST /api/monitor/jobs/{id}` (full edit, agent diff push verification, validation/404, single-active-lock not triggered, `interval_ms` set/clear/omit).
- `web/src/hooks/useMonitor.js` — `updateJob(id, payload)`.
- `web/src/pages/MonitorPage.jsx` — edit mode on `#mon-job-form`, `paths` input, pencil -> `startEditJob`, **Apply** / **Cancel**, offline-assigned-agent indicator, history-key sync.
- `web/assets/css/components.css` — subtle `.is-editing` row highlight for the job being edited (terminal/hacker tokens).
- `web/assets/dist/app.js`, `web/assets/dist/app.css` — rebuilt bundle via `web/build.sh`.
- *(Optional, pending §4.2 approval)* `internal/fleet/fleet.go`, `internal/panel/observe.go` — `PushMonitorConfigsOrdered` for strict `added -> kept -> removed` push order.
