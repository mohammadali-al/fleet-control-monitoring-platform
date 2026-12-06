---
id: T-0120
title: live-machine-push-broadcast-coverage
state: draft            # draft | ready | running | blocked | review | changes | merged | closed
touches: [internal/fleet/bus.go, internal/fleet/fleet.go, internal/panel/ws.go, internal/enroll/enroll.go, cmd/fleet-server/enroll.go, internal/panel/api.go]
tests: [server]
after: []
shares: {}
model: {codex: "gpt-6.1-sol high"}
operator_check: "Backend-observable on /ws/events: a permanent Delete emits {\"type\":\"machine_removed\",\"on\":\"<id>\"}; and a {\"type\":\"machine\"} frame is emitted on a command's queued/running/exited, a watchdog-state change, token enroll/stop/start/detach, and a watchdog-group update. (The cross-browser UX — rows appearing/vanishing live without a reload — lands in P2 when the client consumes these frames.)"
---

## Why
The operator SPA can only discover many machine changes by **re-downloading** `/api/machines` (and
`/api/machines/{id}`) over HTTP, because the server never broadcasts those changes on `/ws/events`.
That is what forces the redundant per-event refetch fan-out and the fast 15 s polls.

This is **P1 of a 3-part effort**. The chosen design (Option 1) is: **keep one bootstrap
`GET /api/machines` on mount, a recovery GET on reconnect, and ONE slow safety poll (~30–60 s)**;
**drop the per-event refetch fan-out and the fast 15 s timers** (that removal is P3). P1 makes the
**server emit a machine event for every visible machine-state change** so the common changes arrive
instantly over the push. P2 (later) changes the client to consume the push as its source of truth;
P3 (later) removes the fast fetches and keeps only bootstrap + recovery + the slow safety poll.

Because a slow safety poll is retained, P1 only has to cover the **normal success paths** of the
common changes; rare edge cases (a persistence failure that leaves an in-memory mutation, a
partial SSH failure, a failed-reboot cleanup, the sub-second queued→running dispatch window before
the agent ACK) are acceptably caught by that slow poll + recovery GET within its interval, and are
listed as residual gaps below. **This task only ADDS broadcasts — it changes no existing fetch,
timer, debounce, or client code.**

## What to build
**Backend only.**

0. **Export a reusable publish entry point.** Add `func (m *Manager) PublishMachine(id string)` that
   calls the existing unexported `m.publishMachine(id)` (`internal/fleet/fleet.go:897`). Reused by
   enroll and the panel groups handler below.

1. **Permanent-delete tombstone.** Permanent `Manager.Delete` removes the registry record, so the
   existing `publishMachine` can't announce it (it no-ops once `Machine(id)` is gone), and
   `toEventMsg` drops a machine event with nil `Info`. Add an explicit removal event:
   - Add `EventMachineRemoved = "machine_removed"` to the consts in `internal/fleet/bus.go`
     (alongside `EventMachine`).
   - In `Manager.Delete` (`internal/fleet/fleet.go:1104`), after `m.cfg.Registry.Remove(id)` +
     `m.reconcile()` + the `m.persistRegistry()` call and just before `return nil`, publish
     `m.bus.publish(Event{Kind: EventMachineRemoved, Machine: id})`. (Note `persistRegistry` returns
     no error — it only logs a save failure — so this is "after the persistence attempt", not a
     guaranteed durable delete; the registry record is already gone from memory regardless.)
   - In `toEventMsg` (`internal/panel/ws.go`), add:
     `case fleet.EventMachineRemoved: return eventMsg{Type: "machine_removed", On: ev.Machine}, true`.
     Reuse the existing `On` field (`json:"on,omitempty"`) to carry the id — it is the only dedicated
     string machine-id field (`Session json:"session,omitempty"` is unrelated; `Machine` is the full-object
     field). Update the `On` field comment (currently "machine id of a command") to also cover
     removal events.

2. **Queued/running counts.** `info()` derives `Queued`/`Running` from the queue snapshot, but
   `onExec` publishes only `EventExec`, so counts change with no machine event. In `onExec`
   (`internal/fleet/fleet.go:1660-1674`, after the `m.bus.publish(Event{Kind: EventExec, ...})`),
   also publish a machine update **only** on count-changing kinds:
   ```go
   switch ev.Kind {
   case exec.EventQueued, exec.EventRunning, exec.EventExited:
       m.publishMachine(machine)
   }
   ```
   Do **not** publish on `EventChunk`/`EventRefused`. (The internal queued→running transition at
   dispatch, `internal/exec/queue.go:264-282`, emits no event until the agent's running ACK; that
   sub-second window is a documented residual gap, not fixed here — see Out of scope.)

3. **Watchdog-state change.** The watchdog-event handler mutates `registry.Machine.WatchdogState`
   (embedded in `MachineInfo`, so it is part of the machine object clients already receive) and
   persists it with no publish. At the end of that handler (`internal/fleet/fleet.go`, the
   `Registry.Update(... ApplyWatchdogEvent ...)` + `m.persistRegistry()` at ~`:2275-2289`), publish a
   machine update when the state actually changed: capture a `changed` bool inside the `Update`
   closure (true only when `ApplyWatchdogEvent` ran, i.e. not the `sameWatchdogPayload` early-return),
   and after `persistRegistry()` do `if changed { m.publishMachine(n.id) }`.
   - This covers only the `watchdog_state` embedded in `MachineInfo`. The **separate top-level
     `watchdog` object** in the machine-detail response (`internal/panel/machines.go:18-75`, policy
     ack + derived state) is NOT in `MachineInfo`; publishing `watchdog_state` does not replace it, so
     the machine-detail fetch for that object must be preserved by P2/P3 (out of scope here).

4. **Enroll-package mutations publish.** The `internal/enroll` service writes the registry directly
   and only calls back `Reconcile` (link reconciliation, no publish):
   - Add a callback to `enroll.Config` (`internal/enroll/enroll.go:66-98`): `Publish func(id string)`
     with a doc comment (nil = no-op, like `Persist`/`Reconcile`).
   - Call it, nil-guarded (`if s.cfg.Publish != nil { s.cfg.Publish(id) }`), for each externally
     visible registry mutation. To also cover the persistence-failure edge (the in-memory mutation is
     retained), place the call so it runs whenever the registry was mutated:
     - `Enroll` (the enrollment method; `Registry.Add` at `:285`, persist `:288`, reconcile `:298`):
       publish `res.MachineID` after reconcile on the success return. (On a save failure `Enroll`
       rolls the entry back via `Registry.Remove` at `:288-290` and returns an error — do **not**
       publish that id.)
     - `Stop` (mutation `:421`, `return s.persist()` `:425`) and `Start` (mutation `:441`, persist
       `:445`): publish the id even if `persist()` errors, because the in-memory `Stopped` change is
       retained; preserve the error return.
     - `Detach` (`Registry.Update Removed=true` `:459`, persist, `s.reconcile()` `:468`): publish the
       id after reconcile even on a persist error (Detach already reconciles on persist failure);
       preserve the error return. (This is an upsert with `removed:true`, NOT a tombstone.)
     - Prefer calling `Publish` **after** releasing `s.mu` where practical, to keep the callback off
       the enroll lock.
   - Wire it: add `PublishMachine(id string)` to the `enrollHost` interface
     (`cmd/fleet-server/enroll.go:27-32`) and set `Publish: h.PublishMachine` in the
     `enroll.New(enroll.Config{...})` literal next to `Reconcile: h.Reconcile` (`:90-99`). Update the
     `fakeHost` test fixture (`cmd/fleet-server/enroll_test.go:22-35`) to implement
     `PublishMachine(id string)` (e.g. record the ids or a count).
   - Note: production `Stop`/`Start` route through `Manager.ServiceControl`, which already publishes
     (`internal/fleet/fleet.go:2004-2010`), so there will be a bounded duplicate machine event on
     those paths. That is acceptable (idempotent upsert on the client); the new callback still covers
     the enroll service's own retained mutation and the runner-fallback path.

5. **Watchdog-group change publishes.** The groups handler updates the registry and returns the new
   machine only to the requesting HTTP client. After its successful persist (where it already does
   `info, _ := s.be.Machine(id)`, `internal/panel/api.go:417-429`), add `s.be.PublishMachine(id)`.
   Add `PublishMachine(id string)` to the panel `Backend` interface (`internal/panel/api.go:24-49`);
   `*fleet.Manager` satisfies it via step 0.

## Out of scope
- **Any client change** (consuming these events, upsert/tombstone handling, ordering, menu-pause) —
  that is **P2**. Do not touch `web/`.
- **Removing or changing any HTTP fetch, debounce, or timer** — that is **P3**. P1 only adds
  broadcasts. (It does add a publish call inside the groups HTTP handler in step 5, but changes no
  request/response contract, fetch, timer, or client file.)
- **`last_seen` freshness.** Do **not** add a periodic all-machines heartbeat. `n.lastSeen` advances
  on every up-poll (`internal/fleet/fleet.go:875-878`) but is only *published* on transitions; the
  ~2 s resource report publishes the latest snapshot (`:2166`) for reporting machines. Known
  limitation: a silent (non-reporting) online machine's server `last_seen` will not refresh over the
  push between the slow safety poll ticks; keeping the relative "ago" label ticking is a client
  render concern in P2.
- The separate machine-detail `watchdog` object (`internal/panel/machines.go:18-75`) — preserved as a
  fetch; its own push contract is a later effort. Do not touch watchdog/evidence/monitor sockets.
- **Residual gaps accepted under this design (backstopped by the recovery GET + slow safety poll,
  NOT by instant push; revisit before/at P3):** the sub-second queued→running dispatch window
  (`internal/exec/queue.go:264-282`); partial/failed SSH onboarding/reprovision and decommission
  where the manager returns on error without publishing (`internal/onboard/ssh.go`,
  `internal/fleet/fleet.go:1038-1042,1082-1087`); failed-reboot cleanup
  (`internal/fleet/reboot.go:190-205`). Do not touch `ssh.go`, `reboot.go`, or `queue.go` in this
  task.

## Done means
- Permanent `Delete` emits `machine_removed`, forwarded on `/ws/events` as
  `{"type":"machine_removed","on":"<id>"}`.
- A `machine` event is emitted on: a command's queued/running/exited transition; a watchdog-state
  change (when it actually changed); token enrollment / stop / start / detach (including the
  persist-failure-but-retained cases for stop/start/detach); and a watchdog-group update.
- `Manager.PublishMachine` is exported and used by `enroll.Config.Publish` and the panel groups
  handler (`Backend.PublishMachine`); the `fakeHost` fixture implements it.
- Existing `EventMachine` upsert behaviour is unchanged, including decommission publishing
  `removed:true`. No HTTP request/response contract, fetch, timer, or client file is modified.
- `go build ./...` reproducible; `scripts/test.sh server` passes. New **server** tests (fixtures
  only, no real data) assert: (a) permanent `Delete` publishes a `machine_removed` bus/ws frame for
  the id; (b) submitting a one-shot publishes a `machine` event whose `Running`/`Queued` reflect the
  queue across its lifecycle; (c) a watchdog-state change publishes a `machine` event (and a repeated
  identical event does not); (d) token enroll, detach, stop, start, and a groups update each publish a
  `machine` event for the id.
- Backend-only; **no web bundle rebuild**.

## Facts this brief relies on
- Event model: `EventMachine`/`EventExec`/`EventManeuver` and `Event{Kind, Machine string, Info
  *MachineInfo, Exec, Maneuver}` — `internal/fleet/bus.go:9-26`; `subBuffer = 4096` at `:32`.
- `publishMachine` no-ops when the machine is absent: `internal/fleet/fleet.go:897-900`. `Machine(id)`
  returns `ok=false` on a failed registry lookup (`:961-965`).
- `toEventMsg` drops a nil-`Info` machine event: `internal/panel/ws.go:69-72`. `eventMsg` has
  `Machine *fleet.MachineInfo` (`:49`), `Session string json:"session,omitempty"` (`:52`), `On string
  json:"on,omitempty"` (`:53`). `/ws/events` subscribes without a filter and forwards every
  successful `toEventMsg` (`internal/panel/ws.go:120-138`).
- `MachineInfo` embeds `registry.Machine` (so `WatchdogState` is serialized in the machine object):
  `internal/fleet/fleet.go:176` (the struct is declared at `:175`). `info()` derives
  `Queued`/`Running` from `n.q.Snapshot()`
  (`StateQueued`/`StateRunning`): `internal/fleet/fleet.go:927-934`. `onExec` publishes only
  `Event{Kind: EventExec, ...}` after recording history: `:1660-1674`. Exec kinds: `EventQueued`,
  `EventRunning`, `EventExited`, `EventChunk`, `EventRefused` (`internal/exec/queue.go:72-76`).
- `Manager.Delete` removes + reconciles + `persistRegistry()` then `return nil`, no publish:
  `internal/fleet/fleet.go:1104-1123`. `persistRegistry()` returns no error and only logs a save
  failure (`:2291-2299`). `Remove`/`Onboard`/`Reprovision` publish on success at `:1087`/`:1042`/`:1068`;
  resource report publishes at `:2166`.
- Watchdog-event handler mutates `WatchdogState` via `Registry.Update(... ApplyWatchdogEvent ...)`
  with a `sameWatchdogPayload` early-return, then `persistRegistry()`, no publish:
  `internal/fleet/fleet.go:2275-2289`.
- `enroll.Config` callback fields (`Persist`, `Reconcile`, `Runner`, `ServiceControl`, ...):
  `internal/enroll/enroll.go:66-98` (no `Publish` yet). Enrollment method is **`Enroll`**: `Registry.Add`
  `:285`, persist `:288`, rollback-on-save-failure `:288-290`, `s.reconcile()` `:298`, returns `res`
  `:300`. `Stop` mutation `:421` / `return s.persist()` `:425`; `Start` mutation `:441` / persist
  `:445`; `Detach` `Registry.Update Removed=true` `:459`, persist, `s.reconcile()` `:468`, error
  return `:469-470`.
- `enrollHost` interface (`Registry`, `CA`, `Reconcile`, `Submit`): `cmd/fleet-server/enroll.go:27-32`;
  `enroll.New(enroll.Config{... Reconcile: h.Reconcile ...})` in `newEnroll` (`:90-99`). Test fixture
  `fakeHost` implements that interface: `cmd/fleet-server/enroll_test.go:22-35`.
- Panel `Backend` interface has `Machines`, `Machine`, `Bus`, no exported publish:
  `internal/panel/api.go:24-49`. The watchdog-groups handler persists then does
  `info, _ := s.be.Machine(id)`: `internal/panel/api.go:417-429`.

## Notes for the doer
- Read `AGENTS.md` and `workflow/rules/enforced.md` first. Backend-only; stay within `touches` (new
  test files are free). Stop on any hook refusal.
- **Implement directly — not two-phase.** Each change is small and mechanical.
- **Lock discipline:** `PublishMachine` takes `m.mu` and calls `q.Snapshot()` (takes `q.mu`). The
  queue callbacks release `q.mu` before `onExec`, and reconcile releases `m.mu` before waiting on
  queues — preserve that; call `PublishMachine`/`m.publishMachine` off any held `q.mu`/`s.mu` where
  practical. The enroll callback (`m.publishMachine`) does not re-enter enroll, so there is no lock
  cycle.
- **Nil-guard** every new callback (`Config.Publish` is nil in enroll tests unless set).
- **Ordering (by design, not a defect):** P1 adds no revision/generation counter — Option 1 keeps a
  recovery GET + slow safety poll as the authority. A transient out-of-order `machine` upsert arriving
  just after a `machine_removed` for the same id is self-corrected on the next recovery GET / slow
  poll; P2's client applies last-writer with the GET as the source of truth. Do not build a revision
  engine here.
- The wire type `{"type":"machine_removed","on":"<id>"}` is consumed by the client in a **later** task
  (P2); emit it exactly so P2 can depend on it. Do not add a client handler here.
- If any cited file / line / symbol does **not** match the code, **STOP and report** — do not guess.
  Append a `log.md` entry ending in the `wf:` footer; commit inside `touches`. The supervisor owns
  review, state, and the whole-suite trial merge.
