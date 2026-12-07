---
id: T-0139
title: projects-and-planning-live-state
state: merged
touches: [internal/project/store.go, internal/baseline/store.go, internal/maneuver/store.go, internal/fleet/project.go, internal/fleet/maneuver.go, internal/panel/project.go, internal/panel/maneuver.go, internal/panel/baseline.go, web/src/hooks/useProjects.js, web/src/hooks/useManeuver.js, web/src/hooks/useBaseline.js, web/assets/dist/app.js]
tests: [server]
after: [T-0138]
shares: {}
model: {codex: "gpt-6.1-sol high"}
---

## Why

Projects applies a run push and immediately reloads four datasets for every qualifying run frame. Projects, runs and planning definitions have different state owners and change at different rates.

## What to build

### Backend

- Register `projects` with T-0133. Publish keyed project/test rows, removals and the active-test lock from successful store changes, including CRUD, start acquisition and run binding, rollback, stop and terminal run reconciliation. Read project/test status and the lock from the same authoritative cut so a terminal row cannot leave a phantom lock. Publish after the store commit succeeds and keep failed writes out of the projection.
- Register `maneuver.definitions`, `maneuver.runs` and `baseline.items`. Publish committed definition CRUD and duplication, and changed run rows and removals from the run owner, including prepare, ready or missed ACK, running, agent status and terminal state. Preserve filtering, display order and current run retention. Publish only changed fields/rows and coalesce unrelated bursts behind the shared bounds. Keep the existing HTTP and maneuver event contracts compatible.
- Reuse `monitor.config` from T-0134 for jobs, assignments and agent selectors. Link committed run changes to their affected test and lock. Leave configuration and definitions to their respective owners.

### Frontend

- Replace the four-way refresh in `useProjects` with independently selected shared entries for projects, maneuver definitions, runs and Monitor config. Reuse those entries in `useManeuver` and use the shared Baseline topic for `useBaseline`. Preserve hook return shapes, page selections, dirty drafts, preview POSTs, report links and explicit mutations. Use topic-targeted reconciliation after actions and fence older results.
- Use the sole legacy adapter for unsupported topics. On supported servers a run frame changes the run and any affected project rows without issuing the former four GETs. Keep status and a local Maneuver playhead separate from data refreshes.

## Out of scope

Test orchestration, reports, plan compilation and editor redesign.

## Done means

- Verify cross-tab definition and project CRUD, duplicate actions, test start and rollback, lock release, ACK and terminal outcomes, reconnect during a test transition and old-server fallback. Local editing and previews still work.
- A run burst sends only relevant state patches and makes no refresh GET per frame. Projects and Monitor can consume the same config entry without duplicate fetches. Project rows and active lock remain coherent during recovery.

## Facts this brief relies on

- `web/src/hooks/useProjects.js:28–34` reads four endpoints. `web/src/hooks/useProjects.js:75–95` applies a run row, then invokes all four reads for qualifying states.
- `web/src/hooks/useManeuver.js:25–29` loads definitions and runs. `web/src/hooks/useManeuver.js:55–69` directly applies run events. `web/src/hooks/useBaseline.js:24–47` uses initial load and hello recovery for Baseline items.
- `internal/panel/project.go:183–213` reads the active lock and returns it with the project list. `internal/fleet/project.go:345–366` reconciles linked tests on terminal run states. `internal/fleet/maneuver.go:716–719` invokes that reconciliation before the existing run publication.

## Notes for the doer

Run `scripts/test.sh server` and `npm --prefix web run build`. Verify and commit regenerated `web/assets/dist/app.js` with the task changes. Record the cross-tab, draft and reconnect checks in the task log.
