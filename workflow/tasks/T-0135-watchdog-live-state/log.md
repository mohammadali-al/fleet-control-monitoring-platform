## Doer entry

Migrated the Watchdog page and the Machines details drawer Watchdog projection onto the T-0133 live-state pipeline (`useLiveState` / `liveStore` over `/ws/events?live=1` and `/api/live/{stream}`), while keeping existing HTTP endpoints and `/ws/watchdog` compatible for legacy servers.

### Backend (`internal/fleet`, `internal/panel`)
- Added fleet Watchdog bus dirty signals (`EventWatchdogHost`, `EventWatchdogEvents`, `EventWatchdogPolicy`, `EventWatchdogDay`) in `internal/fleet/observe.go` and `OnSave` callback wiring in `internal/fleet/policystore.go`.
- Updated `internal/fleet/watchdog.go` and `internal/fleet/fleet.go` to assign stable event identities (`<epoch>-<seq>`) and maintain a bounded retained accepted-event log (`WatchdogEventLog`), mark `EventWatchdogHost` on policy pushes, policy ACKs/refusals, connection transitions, group/membership changes, and day rollover in `poll()`, and emit derived ladder state after `Registry.Update` + persistence in `handleWatchdogEvent`.
- Extracted shared projection helpers in `internal/panel/watchdog.go` and `internal/panel/machines.go` (`projectWatchdogHost`, `summarizeWatchdogHosts`, `buildWatchdogPolicyDoc`, `machineWatchdogStateAt`) and registered four live streams in `internal/panel/live_watchdog.go`:
  - `watchdog.hosts` (`latest`): per-host rows keyed by machine ID with summary/policy metadata; ignores ordinary machine resource telemetry (`EventMachine`) and supports time-derived day rollover.
  - `watchdog.events` (`append`): accepted watchdog event rows with stable identities and replay cursor, bounded to 100 newest rows on baseline, with retained-log gap recovery (`?after=...`) and `410 history_expired` reporting on unavailable ranges.
  - `watchdog.policy` (`latest`): stored policy profile document, effective default, and host/group override names.
  - `watchdog.machine` (`latest`, scoped by machine ID): independent `machine` and `watchdog` rows with authoritative `meta.present` and `meta.server_version`, preventing telemetry bursts from blocking ladder/policy updates and propagating deletions cleanly.

### Frontend (`web/src`)
- Registered `watchdog.hosts`, `watchdog.events`, `watchdog.policy`, and `watchdog.machine` adapters in `web/src/lib/watchdogLive.js` with independent per-topic legacy fallbacks (`/api/watchdog`, `/api/watchdog/events`, `/api/watchdog/policy`, `/api/machines/{id}`).
- Created `web/src/hooks/useWatchdog.js` and migrated `web/src/pages/WatchdogPage.jsx` onto `useLiveState`, retiring the 15 s host/event polling GETs, `/ws/events` + `/ws/watchdog` debounce triggers, and private `/ws/watchdog` socket on the supported path while preserving the 15 s local age-label tick, dirty YAML policy drafts across remote updates, explicit reset/save reconciliation via `refresh()`, and legacy fallback.
- Migrated `web/src/hooks/useMachineDetails.js` onto `watchdog.machine` and updated `MachineDetailsDrawer` in `web/src/pages/MachinesPage.jsx` to share `watchdog.policy` for policy group choices, seeding immediately from the selected list row, letting the revisioned detail become authoritative, propagating true deletion and unavailable backend status, preserving dirty group drafts, and removing the drawer's private 30 s timer, event-triggered GET, and `/ws/watchdog` socket on the supported path.

## Verification

- `npm --prefix web install` and `npm --prefix web run build` passed (`assets/dist/app.js` 674.1kb, `assets/dist/app.css` 48.2kb).
- `node --test web/src/lib/*.test.mjs` passed 33/33 tests (including 4 new suites in `web/src/lib/watchdogLive.test.mjs` covering independent per-topic legacy fallback, late/sub-ms event ordering & 100-row cap & expired-history recovery, `watchdog.machine` `A->B->A` + telemetry burst + deletion, and policy draft version helpers).
- `go test -v ./internal/panel -run "TestWatchdog"` passed 11/11 tests (including 5 new live-stream tests in `internal/panel/live_watchdog_test.go` covering cross-tab `watchdog.hosts` + `watchdog.policy` updates, non-rebuild under ordinary telemetry burst, duplicate/late events & gap recovery & `410 history_expired`, scoped `watchdog.machine` deletion during snapshot + burst + day rollover, and no-Observe 503 handling).
- `go test -race ./internal/fleet -run "TestWatchdog|TestMachinePush"` and `go test -race ./internal/panel -run "TestWatchdog|TestLive"` passed with exit 0.
- `scripts/test.sh server` passed all Go server packages with exit 0.

<!-- wf: commits=HEAD left=- tests=server:pass,panel-watchdog:11/11,web-unit:33/33,race:pass,build:pass blocked=no -->
