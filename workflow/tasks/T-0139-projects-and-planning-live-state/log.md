## Doer entry

Migrated Projects, Maneuvers, and Baseline onto the shared T-0133/T-0141
live-state pipeline while preserving existing HTTP endpoints, legacy
`/ws/events` maneuver broadcasts, hook return shapes, page selections, local
drafts, preview POSTs, report links, and the local Maneuver playhead.

### Backend

- Added post-commit hooks (`OnCommit`) to `internal/project/store.go`,
  `internal/maneuver/store.go`, and `internal/baseline/store.go` invoked after
  atomic disk commits succeed and after store locks are released (failed writes
  and validation errors never trigger notifications). Added single-`RLock`
  `SnapshotCut` to `internal/project/store.go`.
- Defined `EventProject` (`internal/fleet/project.go`) and `EventManeuverRun`
  (`internal/fleet/maneuver.go`), marking `maneuver.runs` dirty on run
  publication and `maxRememberedRuns` eviction while keeping
  `syncProjectTestFromRun` and legacy `EventManeuver` broadcasts intact. Fixed
  a pre-existing `StartManeuver` data race exposed by `-race` by cloning
  `run` before storing it in `maneuverRunEntry`.
- Registered `projects`, `maneuver.definitions`, `maneuver.runs`, and
  `baseline.items` in `internal/panel/live_planning.go` and wired store commit
  hooks in `internal/panel/{project,maneuver,baseline}.go`. `projects` computes
  `meta.active` directly from the same cut's rows so a terminal test row never
  leaves a phantom lock.

### Frontend

- Added shared adapters and reconciliation/status helpers in
  `web/src/lib/livePlanning.js` (including fallback registration of
  `monitor.config` matching T-0134).
- Migrated `web/src/hooks/useProjects.js`, `web/src/hooks/useManeuver.js`, and
  `web/src/hooks/useBaseline.js` onto `useLiveState` with `select` projections,
  sharing the `maneuver.definitions`, `maneuver.runs`, `baseline.items`, and
  `monitor.config` entries across pages with zero duplicate fetches.
- Replaced the four-way refresh with topic-targeted reconciliation
  (`reconcileTopic`) that skips redundant GETs when a push already landed,
  fences older in-flight refreshes, and falls back per-topic to legacy endpoints
  on older servers.
- Rebuilt `web/assets/dist/app.js` via `npm --prefix web run build`.

## Verification

- `npm --prefix web run build` passed (`assets/dist/app.js 676.2kb`, `assets/dist/app.css 48.2kb`).
- `node --test web/src/lib/liveStore.test.mjs web/src/lib/livePlanning.test.mjs`
  passed 23 of 23 tests, covering shared `monitor.config` entry reuse, run
  bursts with zero refresh GETs, cross-tab patches, reconnect during test
  transition, `reconcileTopic` older-GET fencing, and legacy server fallback.
- `go test -race -v ./internal/panel -run "TestPlanningLive|TestManeuverDefinitionsLive|TestProjectsAndManeuverRuns|TestManeuverRunsRetention|TestProjectsReconnect" -timeout 45s`
  passed 5 of 5 tests, verifying cross-tab CRUD and duplication, failed write
  isolation, start/rollback/stop/missed-ACK lifecycle, atomic test+lock cut,
  run retention/order, and reconnect replay during test transition.
- `scripts/test.sh server` passed with exit 0 across all server packages.
- `go test -count=1 ./internal/project/... ./internal/baseline/... ./internal/maneuver/... ./internal/fleet/... ./internal/panel/...`
  passed uncached after the final web build.

<!-- wf: commits=HEAD left=- tests=server:pass,panel-race:5/5,live-js:23/23,build:pass blocked=no -->
