---
id: T-0086
title: monitor-job-full-edit
state: ready            # draft | ready | running | blocked | review | changes | merged | closed
touches: [internal/monitor/jobs.go, internal/monitor/jobs_test.go, internal/panel/monitor.go,
          internal/panel/monitor_test.go, web/src/pages/MonitorPage.jsx, web/src/hooks/useMonitor.js,
          web/assets/css/components.css, web/assets/dist/app.js, web/assets/dist/app.css]
tests: [server]
after: []
shares: {}
model: {claude: "sonnet high"}
operator_check: "On Monitor → Probe config, the job row's edit (pencil) opens a FULL editor pre-filled with the job's current target (ip/origin), paths, probe types, monitor agents, and frequency — not just frequency. Changing any of them and applying UPDATES THE SAME job in place (same job id, history preserved) and re-pushes config to the agents, WITHOUT stopping monitoring (no delete+recreate, no gap for agents that stay). The row reflects the new config immediately."
---

## Why

The monitor job's edit (pencil) only changes the per-target **frequency** (`handleEditInterval`
`MonitorPage.jsx:736` → `POST /api/monitor/jobs/{id}/interval` → `SetTargetInterval`). There is no way to
change the target, paths, probe types, or the set of monitor agents without **deleting and recreating** the
job — which loses the job id/history and causes a monitoring gap. With the single-active-job model (T-0083),
the operator wants the pencil to edit **everything** and apply it as a **live, in-place update** so the
monitor keeps running.

## What to build

**Backend (`internal/monitor/jobs.go`, `internal/panel/monitor.go`): an in-place job update.**
1. A `Jobs.Update(id, spec, agentIDs)` (name the doer's choice) that re-applies a full spec to the EXISTING
   job id: recompute `Targets` from the new origin/ip/paths/probe types across the new agent list, keep the
   job id and `CreatedAt`, and validate exactly as `Create` does (agents online/monitor role, probe/origin
   rules). It must **diff the agents**: agents that remain keep probing, **new** agents get config pushed,
   **removed** agents get an empty config pushed (stop probing) — never tear down the whole job. Preserve
   the frequency override where still applicable.
2. New route `POST /api/monitor/jobs/{id}` (or `/{id}/update`) → handler mirroring `monCreateJob`
   (`:710`) but calling `Update`; same request body shape as create (`url, ip, agents[], paths, probe_types,
   dns_*, interval_ms`). Return the updated job. Reuse the create validation/error mapping. The single-active
   lock is NOT triggered (we are editing the one active job, not creating a second).

**Front-end (`MonitorPage.jsx`, `useMonitor.js`): full edit form.**
3. The pencil opens the **same job form as create**, pre-filled from the job's current config (target,
   paths, probe types, the multi-agent checkbox selection, frequency) in an "edit" mode with an **Apply**
   button that calls the update endpoint (instead of create). Cancel leaves the job unchanged.
4. On apply success, the job row and Live/History reflect the new config; the monitor is not stopped.

## Design decisions to settle in review-1 (design-first)

- **Changing the target identity (ip/origin → `history_key`).** Allowed per "change everything", but a new
  target means a new `history_key`/series. Propose the behavior: keep the old series' history (it just stops
  getting new points) and start the new one under the same job id — vs. restricting the edit to
  paths/probes/agents/frequency and treating a target change as delete+create. Recommend one.
- **Live reconfig semantics.** Confirm "the monitor should go on" = apply is a live re-push with no stop and
  no gap for unchanged agents; spell out the exact push sequence (add new → update existing → clear removed).
- **Frequency override** handling when targets are recomputed (map the override onto the new target ids).

## Out of scope

- The create flow itself, delete, the charts, Live/History rendering, ingest/storage.
- Creating a SECOND job or changing the single-active-job lock.
- Editing while a project test owns the job — if that is a constraint, note it; do not redesign project-test coupling.

## Done means

- The pencil edits target, paths, probe types, agents, and frequency; Apply updates the same job id in place
  and re-pushes to agents with no monitoring teardown; `operator_check` passes.
- Agent add/remove is a correct diff (new get config, removed get empty, unchanged untouched).
- No regression to create, delete, the interval route, or the single-active lock.
- `gofmt`/`go vet`/`go build`/`scripts/test.sh server` green (+ tests for Update: field changes, agent
  add/remove diff, validation errors, history/id preserved); bundle rebuilt (`web/build.sh`).

## Facts this brief relies on

- No update endpoint today; routes are create/delete/interval: `internal/panel/monitor.go:41-43`
  (`monCreateJob:710`, `monDeleteJob:817`, `monInterval:851` → `SetTargetInterval`). Edit = interval only:
  `web/src/pages/MonitorPage.jsx:736` (`handleEditInterval`).
- Create form + payload to mirror: `handleCreateJob` `MonitorPage.jsx:696`, `jobForm` reset `:730`
  (`url, ip, interval_ms, dns_name, dns_server` + probe-type + multi-agent selection).
- Job shape + single-active model (T-0083): `internal/monitor/jobs.go` (`Create(spec, []string)`,
  `Job.Agents`, `Targets` as the agent×target expansion, `SetTargetInterval`, `PushMonitorConfigs`,
  `ConfigFor(agent)` filters by agent, unselected agents get an empty target list).
- Panel UI language English (D-0003); React SPA contract (T-0047).

## Notes for the doer

- **Design-first:** write `review-1.md` covering the `Update` method + diff semantics, the new route, the
  front-end edit-mode form, and the three decisions above; STOP for supervisor review before coding.
- Reuse the existing create form component/state for edit mode — do not build a second form.
- Use the UI/UX reference repo `https://github.com/nextlevelbuilder/ui-ux-pro-max-skill` for any visual
  design (doer, not supervisor); keep the terminal/hacker skin.
