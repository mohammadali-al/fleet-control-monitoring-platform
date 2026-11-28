---
id: T-0080
title: monitor-agent-per-job-selection
state: merged
touches: [internal/monitor/jobs.go, internal/monitor/jobs_test.go, internal/panel/monitor.go, internal/panel/monitor_test.go,
          internal/fleet/project.go, internal/panel/project.go,
          web/src/pages/MonitorPage.jsx, web/src/hooks/useMonitor.js, web/assets/dist/, web/assets/css/components.css, web/dist/index.html]
tests: [server]
after: [T-0058]
shares: {}
model: {claude: "sonnet high"}
operator_check: "Creating a monitor job now REQUIRES choosing which monitor agent runs it (a required dropdown of available agents), and each monitor agent runs exactly ONE job — once an agent is assigned to a job it's no longer offered for another. A single agent can hold up to 10 probe targets (was 3). Picking a busy/offline agent, or a job needing more than 10 targets, is rejected with a clear message."
---

## Why

Operator-requested change to how monitor jobs bind to monitor agents. Today placement is automatic and
shared: `Create` takes the whole pool of online monitor agents and **packs** targets across them (up to
`MaxTargetsPerAgent = 3` each, via `pickAgent`), so the operator can't choose the agent and several jobs
share one agent. The operator wants:

1. **Raise the per-agent cap** `MaxTargetsPerAgent` from **3 → 10** (hardcoded).
2. **Required agent selection:** the operator must pick which monitor agent runs each job (not optional,
   no auto-packing).
3. **One agent = one job (exclusive):** a monitor agent participates in exactly one monitor job; once it's
   assigned, it's not offered for another job.

(The current confusing "no monitor agent has room" error came from the 3-target cap; this change both
raises the cap and makes placement explicit.)

## What to build

### Backend — `internal/monitor/jobs.go`

1. **Cap:** `MaxTargetsPerAgent = 10` (`:27`). Review `MinTargetsPerAgent = 2` (`:26`) and the packing
   helper `pickAgent` (`:581`) — they exist to spread/pack targets across a pool, which no longer applies
   under one-job-per-agent. Remove/neutralize the packing path and the `Min` spread; keep the code simple.
2. **Required, exclusive agent on Create:** change `Create(spec Spec, agents []string)` (`:279`) to take a
   **single required `agentID string`** (the operator's choice). Inside:
   - reject empty `agentID`;
   - reject if `agentID` **already hosts a job** (scan `j.byID` for any job whose `Targets` use that agent)
     → a new `ErrAgentBusy` ("monitor: that monitor agent already runs a job");
   - build the job's targets (`initialTargets`) and reject if their count **> MaxTargetsPerAgent (10)**
     → `ErrNoCapacity`;
   - assign **all** the job's targets to `agentID` (no packing).
   The caller validates the agent is a real online monitor agent (below).
3. **AddPath** (`:374`) no longer needs an agents pool — the job is already bound to one agent; place the
   new path's target on that same agent, rejecting if it would exceed 10 (`ErrNoCapacity`).
4. Update all callers and `internal/monitor/jobs_test.go` for the new signatures and the exclusivity /
   10-cap behavior.

### Backend — `internal/panel/monitor.go`

5. **Create handler** `monCreateJob` (`:654`): add a **required `Agent string`** field to `jobBody`;
   validate it is a non-empty id of an **online, non-removed monitor agent** (from `s.be.Machines()`,
   `RoleMonitor`), returning 400 with a clear message otherwise; pass that one `agentID` to `Create`
   (replace the "collect all monitor agents" block at `:697-703`). Surface `ErrAgentBusy` as a clear
   4xx (extend the `monitorStatus`/error mapping that already handles `ErrNoCapacity`, `:50`).
6. **Advertise which agents are free:** the `/api/monitor/config` agents list (`:580-587`, `monAgent`
   `:73`) should let the UI offer only assignable agents — add a field such as `job_id string` (or
   `busy bool`) per agent (an agent is busy when some job's targets use it), alongside the existing
   `State`/`Targets`/`Max`.

### Backend — project-test auto-create path (`internal/fleet/project.go`, `internal/panel/project.go`)

A. `(*Manager).createTestMonitorJob` (`internal/fleet/project.go`, calls `jobs.Create(spec, monitorAgents)`)
   is the automatic monitor-job creation when `StartProjectTest` runs with `CreateMonitor: true`. Keep this
   flow **automatic** — do NOT add an agent field to `StartProjectTestRequest`. Instead, `createTestMonitorJob`
   **auto-selects a single free online monitor agent** (one not already hosting a job) and passes that
   `agentID` to the new `Create`; if no free monitor agent is available, return a clear error
   (`ErrNoMonitorAgent`/`ErrAgentBusy`) that `StartProjectTest` surfaces. This is one-agent-per-job selection,
   not packing.
B. Map `ErrAgentBusy` to a clear 4xx in `internal/panel/project.go`'s error handling (beside the existing
   `ErrNoCapacity` mapping, ~`:118-120`), so the project-test API reports it cleanly.
C. Test callers of `jobs.Create(spec, []string{...})` in other packages (e.g. `internal/fleet/*_test.go`,
   `internal/agent/monitor_test.go`) are test files — free to update per enforced.md R-01; fix them to the
   new signature.

### Frontend — `web/src/pages/MonitorPage.jsx` (+ `useMonitor.js`)

7. In the **Probe config** create form (`handleCreateJob` `:641`, `createJob` `:268`, state near `:311`),
   add a **required monitor-agent `<select>`** populated from `config.agents` (`configAgents` `:723`),
   offering only **online, free** agents (not busy, per step 6). Include the chosen `agent` in the
   create payload (`:663`). **Disable "Create job" until an agent is chosen**, and when no free agent is
   available show a clear hint ("All monitor agents are assigned; free one or add another."). Update any
   helper copy to reflect one-agent-per-job.
8. **Rebuild + commit the SPA bundle** (`./web/build.sh`).

## Out of scope

- No change to probe execution, result ingestion, history, Grafana, or the global settings.
- No auto-reassignment/rebalancing of jobs across agents; no multi-agent jobs.
- No change to `MinTargetsPerAgent` semantics beyond what step 1 requires to keep the build/tests coherent.

## Done means

- The create form requires an agent pick (dropdown of free online monitor agents); the job's targets all run
  on that agent; that agent is then not offered for other jobs; one agent can hold up to 10 targets.
- Picking a busy or offline agent, or a job exceeding 10 targets, fails with a clear message.
- `gofmt -l .` empty, `go vet ./...` clean, `go build ./...` ok, `scripts/test.sh server` passes (updated
  `jobs_test.go` + `monitor_test.go`); `check-app` clean on the Monitor page (light + dark) if available;
  bundle rebuilt + committed.

## Facts this brief relies on

- Placement/caps: `internal/monitor/jobs.go` — `MinTargetsPerAgent` `:26`, `MaxTargetsPerAgent` `:27`,
  `ErrNoCapacity`/`ErrNoMonitorAgent` `:48-49`, `Create(spec, agents []string)` `:279`, `AddPath(..., agents)`
  `:374`, `loadLocked` `:568`, `pickAgent` `:581`, `initialTargets` (~`:597`). `Spec` `:53`.
- API: `internal/panel/monitor.go` — `routesMonitor` `:35`, `monCreateJob` `:654` (builds all-monitor-agents
  list `:697`, calls `Create` `:703`), error mapping `:50`, `/api/monitor/config` agents `:580-587`,
  `monAgent` `:73`.
- Frontend: `web/src/pages/MonitorPage.jsx` — `handleCreateJob` `:641`, `createJob` from `useMonitor` `:268`,
  probe-type state `:311`, `configAgents` `:723`, agents table `:2256`. Committed bundle:
  `web/assets/dist/app.{js,css}`, `web/dist/index.html` (`web/build.sh`).

## Notes for the doer

- Run `./scripts/wf start T-0080` before committing; commit only inside `touches` + append `log.md` with the
  `wf:` footer. Do NOT push/merge/branch-delete, edit `state:`, or touch decisions/generated/other tasks. A
  hook refusal means STOP and report.
- Operator-specified behavior — implement directly, no design handback. Keep the model simple: one job ↔ one
  agent. Update tests to match. UI language English (D-0003).
