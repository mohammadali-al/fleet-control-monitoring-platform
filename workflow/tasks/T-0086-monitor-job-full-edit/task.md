---
id: T-0086
title: monitor-job-full-edit
state: merged           # draft | ready | running | blocked | review | changes | merged | closed
touches: [internal/monitor/jobs.go, internal/monitor/jobs_test.go, internal/panel/monitor.go,
          internal/panel/monitor_test.go, web/src/pages/MonitorPage.jsx, web/src/hooks/useMonitor.js,
          web/assets/css/components.css, web/assets/dist/app.js, web/assets/dist/app.css]
tests: [server]
after: []
shares: {}
model: {claude: "sonnet high"}
operator_check: "On Monitor → Probe config, the job row's edit (pencil) opens an editor pre-filled with the job's config. The TARGET (ip / origin / dns) is shown READ-ONLY and cannot be changed; the editable fields are paths, probe types, monitor agents, and frequency. Applying UPDATES THE SAME job in place (same job id and target identity, history preserved) and re-pushes config to the agents WITHOUT stopping monitoring (no gap for agents that stay). To monitor a different target, the operator deletes the job and creates a new one."
---

## Why

The monitor job's edit (pencil) only changes the per-target **frequency** (`handleEditInterval`
`MonitorPage.jsx:736` → `POST /api/monitor/jobs/{id}/interval` → `SetTargetInterval`). There is no way to
change the target, paths, probe types, or the set of monitor agents without **deleting and recreating** the
job — which loses the job id/history and causes a monitoring gap. With the single-active-job model (T-0083),
the operator wants the pencil to edit **everything** and apply it as a **live, in-place update** so the
monitor keeps running.

## What to build

**The target identity (ip / origin / dns) is IMMUTABLE on edit (Option B, operator decision 2026-11-29).**
A job = one target = one `history_key`/series. Editing never changes ip/origin/dns; to point at a different
target the operator deletes the job and creates a new one. This keeps one job ↔ one target ↔ one history
series, and makes the update simpler (no `history_key` recompute, no series/`setHistoryKey` switching).

**Backend (`internal/monitor/jobs.go`, `internal/panel/monitor.go`): an in-place job update.**
1. A `Jobs.Update(id, spec, agentIDs)` (name the doer's choice) that re-applies the EDITABLE fields to the
   EXISTING job — **keeping the existing ip / origin / dns / `HistoryKey` / id / `CreatedAt` unchanged**, and
   recomputing `Targets` only from the new **paths / probe types** across the new **agent** list. It must
   **reject** (or ignore with a clear error) any attempt to change ip/origin/dns — the handler should not
   even accept a different target. Validate the editable fields as `Create` does. **Diff the agents**: agents
   that remain keep probing, **new** agents get config pushed, **removed** agents get an empty config pushed
   (stop probing) — never tear down the whole job. Preserve the frequency override where still applicable.
2. New route `POST /api/monitor/jobs/{id}` (or `/{id}/update`) → handler mirroring `monCreateJob`
   (`:710`) but calling `Update`; body carries the editable fields (`agents[], paths, probe_types, interval_ms`)
   — the target fields, if sent, must match the existing job (reject a mismatch). Return the updated job.
   Reuse the create validation/error mapping. The single-active lock is NOT triggered (editing the one job).

**Front-end (`MonitorPage.jsx`, `useMonitor.js`): edit form.**
3. The pencil opens the **same job form as create**, pre-filled from the job's current config, in an "edit"
   mode. The **target fields (ip / origin / dns) are shown READ-ONLY / disabled** (so the operator sees what
   is being edited but can't change identity); the editable inputs are **paths, probe types, the multi-agent
   checkbox selection, and frequency**. An **Apply** button calls the update endpoint; **Cancel** leaves the
   job unchanged.
4. On apply success, the job row and Live/History reflect the new config; the monitor is not stopped.

## Design decisions to settle in review-1 (design-first)

- **Changing the target identity (ip/origin/dns → `history_key`) — DECIDED: NOT allowed (Option B).** The
  target is immutable on edit; edit covers paths/probes/agents/frequency only; a target change is delete +
  create. (This replaces the earlier "allow in place" direction — do not implement history_key recompute or
  series switching.)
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
