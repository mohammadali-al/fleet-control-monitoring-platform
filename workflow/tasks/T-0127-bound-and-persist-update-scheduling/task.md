---
id: T-0127
title: Put manual updates on a durable bounded scheduler
state: draft
touches: [internal/config/config.go, internal/fleet/fleet.go, internal/fleet/open.go, internal/fleet/update.go, internal/fleet/reboot.go, internal/panel/api.go, internal/panel/machines.go, internal/enroll/server.go]
tests: [server]
after: [T-0126]
shares: {}
model: {codex: "gpt-6.1-sol high"}
---

## Why

Bulk sends share one deadline, and a result can arrive before the operation exists. The scheduler needs independent attempt budgets and durable ownership of each operation.

## What to build

### Backend

Persist machine, request ID, generation, artifact pin, phase, operator source, idempotency key, cancel intent, and terminal outcome before sending or publishing. Use one transactional enqueue path for single and bulk requests. Recover the queue and catalog references before dispatch. Duplicate triggers for the same machine and target return the existing operation. A different target waits until the previous operation is resolved. Respect the stable runtime's controller fence from T-0125.

Start with three dispatch workers and three concurrent transfers, with configurable bounded admission. Start each send budget when its worker takes the request. Limit actual HTTP streams and channel transfers together. Move disk work and chunk writes off the control reader with bounded buffering and room for control traffic. Release transfer capacity on close or pause. For v1, keep ambiguous sends tracked and expose the uncertainty. Only unsent legacy work can be canceled definitively. An active legacy cancel must neither remove tracking nor imply that a reboot or fresh update is safe.

### Frontend

None. Keep legacy panel response fields and meanings during the transition. Add an explicit opt-in response for queue-first callers with per-machine operation IDs and truthful queued outcomes. Legacy aggregate counts must count actual dispatches, with any deferred dispatch visible in machine state.

## Out of scope

Agent-side cancellation, automatic policy, and v2 activation or verification. Keep legacy update frames unchanged.

## Done means

- Eight requests use independent budgets and bounded waves. One slow node cannot exhaust a later node's budget.
- A synchronous result survives dispatch completion. Controller restart preserves queued operations, active pins, and cancel intent.
- Duplicate triggers cannot create another active operation. An ambiguous legacy write cannot cause a blind redispatch or unblock a conflicting reboot.
- A saturated data path still carries small control messages.

## Facts this brief relies on

- `internal/panel/machines.go:188` creates one deadline for the bulk handler.
- `internal/fleet/update.go:408` passes that context to each update in the loop.
- `internal/fleet/update.go:347` sends the command before `internal/fleet/update.go:357` stores its state.
- `internal/fleet/fleet.go:677` calls the chunk handler directly from the agent envelope handler.
- `internal/fleet/reboot.go:172` uses the current update phase to guard reboot.

## Notes for the doer

Use T-0126's catalog and keep pins live through reconciliation. Use an append-only or transactional operation store. Keep network sends and panel publication outside state transactions.
