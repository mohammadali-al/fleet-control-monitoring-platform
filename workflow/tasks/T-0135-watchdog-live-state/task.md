---
id: T-0135
title: watchdog-live-state
state: merged
touches: [internal/fleet/fleet.go, internal/fleet/watchdog.go, internal/fleet/policystore.go, internal/fleet/observe.go, internal/panel/watchdog.go, internal/panel/machines.go, web/src/pages/WatchdogPage.jsx, web/src/pages/MachinesPage.jsx, web/src/hooks/useMachineDetails.js, web/assets/dist/app.js]
tests: [server]
after: [T-0134]
shares: {}
model: {codex: "gpt-6.1-sol high"}
---

## Why

Watchdog reloads both host rows and recent events whenever its feed or an unrelated machine message arrives. The machine drawer also fetches the whole detail response on matching Watchdog messages.

## What to build

### Backend

- Register `watchdog.hosts`, `watchdog.events`, `watchdog.policy` and machine-scoped `watchdog.machine` with T-0133. Reuse the host summary, effective policy and drawer projections so each preserves its existing semantics. The scoped stream must supply the detail machine, server version, authoritative presence and drawer-specific watchdog fields. Sequence the watchdog projection independently of ordinary machine fields so telemetry cannot prevent policy and ladder updates.
- Drive scoped dirty keys from accepted events, policy push attempts and ACK/refusal, policy saves, relevant group, connection and membership changes, persisted ladder changes, reset reports and time-derived day rollover. Emit derived ladder state after the registry update. Compare projected values and batch relevant changed keys; ordinary machine telemetry must not rebuild every host.
- Publish complete recent event rows with stable identities and a replay cursor from accepted events, with the current ordering, filtering and row bounds. Recover gaps from retained events or mark unavailable ranges. Keep the existing Watchdog HTTP endpoints and legacy socket compatible.

### Frontend

- Switch host rows, summary, policy and recent events to shared subscriptions. Keep a local age-label tick and protect dirty policy drafts during remote changes. Retire the 15 s host/event GETs, machine- and Watchdog-event debounce and second socket under the supported adapter. Route explicit reset and save feedback through the same reconciliation path.
- Use the scoped detail stream in the drawer and share the policy topic for group choices. Seed from the selected list row immediately and let the revisioned detail become authoritative for that selection. Propagate true deletion and unavailable backend status. Remove the drawer's private 30 s timer, event-triggered GET and socket on the supported path. Preserve the selected drawer, error handling and dirty group draft. Choose the legacy adapter independently for an unsupported topic.

## Out of scope

Watchdog ladder and policy semantics, reset behavior, enrollment controls and the Machines registry hook cutover.

## Done means

- Accepted events, resets, policy push success/refusal and group/connection changes promptly update the appropriate projections without event-triggered `/api/watchdog`, `/api/watchdog/events` or `/api/machines/{id}` GETs.
- Verify old-server fallback, duplicate and late events, a dropped delivery, day rollover, machine deletion during a snapshot and drawer A→B→A. Policy/counter fields keep advancing during a machine-update burst and local drafts survive remote edits.

## Facts this brief relies on

- `web/src/pages/WatchdogPage.jsx:169–205` pairs host and event refreshes for a 300 ms debounce, a 15 s interval and shell events. `web/src/pages/WatchdogPage.jsx:215–232` uses the dedicated socket as another refresh trigger.
- `web/src/hooks/useMachineDetails.js:39–74` fetches machine, watchdog and server version. `web/src/hooks/useMachineDetails.js:101–102` starts the 30 s interval. `web/src/hooks/useMachineDetails.js:149–164` refreshes on reconnect and matching events.
- `internal/fleet/watchdog.go:161–170` records policy ACK fields, and `internal/fleet/watchdog.go:187–205` deduplicates, retains and forwards events. `internal/fleet/policystore.go:68–71` documents the legacy feed's lag behavior.
- `internal/panel/watchdog.go:205–229` builds host and policy state. `internal/panel/watchdog.go:252–277` limits and sorts the event projection. `internal/panel/machines.go:40–75` composes the worker drawer's watchdog fields.

## Notes for the doer

Run `scripts/test.sh server` and `npm --prefix web run build`. Verify and commit regenerated `web/assets/dist/app.js` with the task changes. Use an isolated fixture and record cross-tab and network checks in the task log.
