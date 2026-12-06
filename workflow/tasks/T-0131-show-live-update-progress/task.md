---
id: T-0131
title: Show automatic and manual updates live in Machines
state: draft
touches: [internal/fleet/bus.go, internal/fleet/fleet.go, internal/fleet/update.go, internal/panel/api.go, internal/panel/machines.go, internal/panel/ws.go, web/src/hooks/useMachines.js, web/src/hooks/useMachineDetails.js, web/src/lib/events.jsx, web/src/pages/MachinesPage.jsx, web/assets/dist/app.js]
tests: [server]
after: [T-0130, T-0123]
shares: {}
model: {codex: "gpt-6.1-sol high"}
---

## Why

An administrator opening Machines just after a release needs to see automatically queued updates immediately and watch their transitions without polling for each change.

## What to build

### Backend

Use one versioned machine projection for list and detail GETs and the existing machine pushes. Include update source, release and operation IDs, generation, target version and digest, phase, bytes and total, last progress, defer or failure reason, and allowed actions. Publish queueing after the durable write, before a transfer slot opens. Publish phase changes promptly and coalesce byte-only progress.

Use a monotonic revision within each owner epoch. Advance the epoch at ownership handoff and fence stale owner events. Carry revision metadata on removals and snapshot recovery, so a delayed GET or push cannot revive an older row. Supply revision metadata through the façade for stock projections while keeping legacy outcome semantics. Add authenticated campaign pause and resume actions. Keep existing event names and make the new fields additive.

### Frontend

Show Automatic or Operator on an update, with queued, deferred, downloading, activating, recovery, and terminal states. Keep request-scoped cancel and retry, and show campaign pause and resume using server eligibility. Remove the browser's elapsed-time rule for allowing a retry. Merge GETs and pushes by epoch and revision in list and drawer. Preserve the bootstrap GET, one recovery GET per reconnect, slow safety polling, and T-0123's selective enrollment refresh. Include the rebuilt embedded bundle in the future implementation.

## Out of scope

A separate dashboard, a new agent protocol, per-progress-event HTTP refresh, and enabling automatic campaigns by default.

## Done means

- A new tab sees automatic queued work in the first GET. Two open tabs observe later phase and byte changes over pushes. Manual updates remain labeled Operator.
- Delayed GETs, stale owner events, and pre-removal pushes cannot regress either view or resurrect a removed row.
- Operator controls show truthful eligibility during pause, cancellation, legacy operation, and unknown outcomes.
- A progress burst produces no list, drawer, or enrolled-table refetch storm, and the behavior is present in the embedded app.

## Facts this brief relies on

- `internal/fleet/fleet.go:183` already exposes agent update state in MachineInfo.
- `internal/panel/ws.go:73` emits a machine snapshot and `internal/panel/ws.go:75` emits its removal event.
- `web/src/hooks/useMachines.js:113` consumes machine pushes in the list.
- `web/src/hooks/useMachineDetails.js:124` handles machine snapshots in the drawer.
- `web/embed.go:12` embeds the assets tree and application shell.

## Notes for the doer

Use T-0130's scheduler state and T-0123's enrollment behavior. Verify both snapshot orders in the served app and complete the repository's UI self-check.
