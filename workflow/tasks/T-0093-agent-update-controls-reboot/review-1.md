# T-0093 review-1: design (agent update controls, force reboot, stale-status reconcile)

Design-first. No application code was written. All brief facts were checked against the code on `main`
(9148925) and hold, with the exceptions listed under "Brief vs. code" below.

## Brief vs. code (facts checked)

All `file:line` facts hold: `AgentUpdateState` `update.go:41-42`, `sweepStalledUpdates` `:111-141`,
`UpdateAgent` version compare `:197-198`, `ServerVersion` `:71-76`, `updateState`/`setUpdateState` `:98-104`,
update routes `api.go:63-64`, `ServiceController` `monitor.go:51`, service-control handler `agentdial.go:262`
(brief says `:258`, off by 4, same function).

Three things the brief did not say, which shape the design:

1. **`touches` gap.** The shared service-control handler is `handleServiceControl` in
   `internal/agent/servicecontrol.go`, and the worker runtime dispatches in `internal/agent/worker.go:195`.
   Neither is in `touches`. See "Touches request" at the end; the recommended design needs only
   `servicecontrol.go` added.
2. **`UpdateAgent` does not check the stored state.** Only the UI blocks a re-push
   (`isAgentUpdateInProgress`, `MachinesPage.jsx:384`). So "cancel" is about clearing a UI/state lock, not
   lifting a server-side block.
3. **The agent has its own lock.** `agentUpdater.handleUpdate` (`internal/agent/update.go:362`) rejects a new
   `agent-update` with `failed: "an agent update is already in progress"` while `u.updating` is true. A hung
   HTTP download can hold it for up to `updateHTTPTimeout` = 10 min (`update.go:33`).

---

## A. Cancel / force re-init

### State transition
New `Manager.CancelAgentUpdate(machine string) (AgentUpdateCancelOutcome, error)` in `internal/fleet/update.go`.

- Machine must exist and not be removed (`ErrUnknown` otherwise). It does **not** require the agent to be
  online: a stale entry on an offline machine must be clearable.
- Under `updMu`: if an entry exists in `requested | downloading | applying | failed`, delete it
  (`delete(m.updates, id)`), remember the old `RequestID` in a new tombstone map
  `updCanceled map[string]string` (one reqID per machine), then `publishMachine(id)` so `/ws/events`
  clears the cell live. Terminal `ok` is also clearable (harmless, lets the operator dismiss it).
- Outcome: `{machine, status: "canceled"|"noop", previous_status, request_id}`. No entry -> `noop`, HTTP 200
  (idempotent; a double click is not an error).

### Late agent reports after a cancel (race the brief did not mention)
Today `recordAgentUpdateResult` (`update.go:~305`) only drops a report when `cur != nil` and the request ids
differ. After a reset `cur == nil`, so a late `downloading`/`failed` from the cancelled request would silently
re-create the state. Fix: at the top of that critical section, if `updCanceled[id] == env.ID`, drop reports
with status `downloading | applying | failed`. `ok` is still accepted (it is a fact: the agent really is on
the new version; it also feeds the registry version). `UpdateAgent` deletes the tombstone when it dispatches a
new request (the new RequestID then protects against the old one through the existing check).

### Does cancel signal the agent? Recommendation: NO, reset server state only.
- Brief: "the simplest that unblocks re-init". Server-only reset unblocks the operator immediately and covers
  the real stuck cases (older agent that ignores `agent-update`; swept/failed state; lost result).
- An abort message needs a new envelope + agent changes in `internal/agent/update.go` (not in `touches`) and a
  cancellable `runUpdate` context; and aborting mid-"applying" (binary already swapped, restart in flight) is
  actively unsafe (could orphan a pending-rollback file). Not worth it for this task.
- Honest edge: if the agent's goroutine is genuinely hung in a download (`updating == true`), an immediate
  re-push is answered by the agent with `failed: "an agent update is already in progress"`. That is recorded
  for the *new* request and shown as `Update failed: an agent update is already in progress`, which is
  accurate and self-explanatory; the hung download ends by itself within 10 min. Documented in the UI hint
  and the log; an agent-side abort is a follow-up if this proves common.

### Route
`POST /api/machines/{id}/update/cancel`, body empty or `{}` (same decode pattern as `updateMachine`,
`machines.go:92`). `s.live` already enforces JSON content type. Registered in `routesAPI` next to
`:63-64`; the literal `/update/cancel` does not conflict with `/update` or `/update-outdated` in Go's mux.
Responses: 200 outcome, 404 unknown machine. Audit line at Info:
`agent self-update canceled`, `operator`, `machine`, `previous_status`.
Backend interface (`api.go:Backend`) gains `CancelAgentUpdate`; `*fleet.Manager` is its only implementer
(checked: no test fakes implement `Backend`).

### UI (update cell, `VersionCell` + details drawer)
`VersionCell` currently shows only `formatUpdateStatus` text. Add small ghost buttons (`btn btn--sm`) under it:

| Stored state | Controls | Action |
|---|---|---|
| `requested/downloading/applying` | `Cancel update` | `POST .../update/cancel` |
| `failed` | `Retry` (shown only when online and outdated) + `Dismiss` | Retry = existing `updateMachineOne`; Dismiss = cancel endpoint |

No confirm dialog: cancel is non-destructive and reversible. Toast: `Update canceled for {id}.` /
`Nothing to cancel for {id}.`. After success the row's `isAgentUpdateInProgress` is false (state is gone), so
the existing Update controls re-enable immediately (this is the "without waiting for the stall timeout"
operator check). The client-side 6-min staleness fallback stays. `VersionCell` gets two new props
(`onCancelUpdate`, `onRetryUpdate`, plus a `busy` flag) wired from the page; the drawer's "Update status" row
gets the same buttons. Both buttons carry visible text (not icon-only), keyboard focusable, status text is
icon/text not colour-only (per the project's UI/UX reference rules in `workflow/design/panel.md` Method
table).

---

## B. Force reboot

### Transport: extend service-control with a `reboot` action (recommended), not a new envelope
Reasons, in order of weight:

1. **Old-agent behaviour is graceful.** An agent that does not know the action replies through the existing
   `default:` branch with `Error: unknown service-control action "reboot"`. The panel then shows "this agent
   is too old to reboot the host; update it first". A new envelope type would be silently ignored by old
   agents (`monitor.go`/`agentdial.go` `default:` -> Debug log), leaving the operator with a timeout and no
   explanation, and old agents are exactly the ones in the fleet today (0.8.x).
2. **No per-runtime dispatch.** Worker (`worker.go:195`), monitor (`monitor.go:313`) and dialing monitor
   (`agentdial.go:262`) already route `TypeServiceControl` to the single shared `handleServiceControl`. One
   `case` covers all three runtimes; a new type would need three dispatch edits (worker.go is outside
   `touches`).
3. **Reuses** the request/result correlation (`scPending`), the 10 s timeout, result envelope and the existing
   fleet tests/fakes.

Envelope change (`internal/channel/envelope.go`): add `ServiceActionReboot = "reboot"` and update the
comments ("stop | start | status | reboot"). No new `Type*` constant. Payload unchanged
(`ServiceControlPayload{Action:"reboot"}`).

### Agent side
- New optional interface (same pattern as `ServiceRestarter`, `servicecontrol.go:34`), in a **new file**
  `internal/agent/reboot.go`:
  ```
  type HostRebooter interface {
      CanReboot() error            // synchronous preflight (privilege, tool present, supported OS)
      Reboot(ctx context.Context) error
  }
  ```
  `*osServiceController` implements it. Existing fakes that only implement `ServiceController` are
  unaffected (the handler does a type assertion; no match -> error "host reboot not supported").
- `handleServiceControl` gets one `case channel.ServiceActionReboot:` (this is the single edit in
  `servicecontrol.go`):
  1. `rb, ok := ctrl.(HostRebooter)`; not ok -> `res.Error = "host reboot not supported by this agent"`.
  2. `rb.CanReboot()` error -> `res.Error` (returned synchronously to the panel, so the operator sees *why*:
     "agent is not running as root", "systemctl not found", "unsupported OS").
  3. Success path: `res.OK = true; res.State = "rebooting"`, log Warn `host reboot requested`, then start a
     goroutine that waits `rebootDelay` (2 s; package var so tests set it to ~0) and runs
     `rb.Reboot(context.WithoutCancel(ctx))`. The result envelope is sent by the existing
     `sendServiceControlResult` right after the switch, i.e. **ack first, reboot after**; we never depend on
     a reply from a host that is going down. A failure in the deferred `Reboot` is logged (Warn) and, if the
     agent is still up, nothing else changes; the panel's "not observed" state (below) surfaces it.

### Exact host command per OS (in `osServiceController.Reboot`, run via the existing `c.run` runner so tests
inject a fake)
| OS | `CanReboot` checks | Command |
|---|---|---|
| linux | `os.Geteuid()==0` (agent is privileged by design) and `systemctl` in PATH, else `shutdown` in PATH | `systemctl reboot --no-block`; fallback `shutdown -r now` |
| darwin | `os.Geteuid()==0` and `/sbin/shutdown` present | `/sbin/shutdown -r now` |
| other | always error `unsupported OS "<goos>"` | none |

`--no-block` makes `systemctl` return as soon as the job is queued (the host then stops the agent unit as part
of shutdown), so the call cannot hang the goroutine. This is the same command the watchdog uses for its
reboot stage (`internal/watchdog/actuator.go:197`, plain `systemctl reboot`), so behaviour is consistent. A
manual reboot does **not** touch the watchdog's `RebootsToday` cap: that counter moves only on a
`watchdog-ev` reboot action the agent's watchdog emits, which this path never produces.

### Panel: endpoint + guards
`POST /api/machines/{id}/reboot`, body `{"confirm":"<machine id>","force":false}` (decoded with
`DisallowUnknownFields`, like other handlers). New `Manager.RebootHost(ctx, machine, confirm string, force bool)`
in a **new file** `internal/fleet/reboot.go`, which runs the guards then calls `m.ServiceControl(ctx, id,
channel.ServiceActionReboot)` (its action whitelist at `fleet.go:~1890` gets `reboot` added; its post-result
switch ignores it, so `Stopped` is untouched). Handler in `machines.go`; reuses `fleet.ErrBusy` -> 409 and
`fleet.ErrBadRequest` -> 400 (both already mapped in `statusFor`).

**Guard (all enforced server-side; the UI only mirrors them):**
1. **Typed confirmation.** `confirm` must equal the machine id, else 400. A stray click, a replayed request or
   a script cannot reboot a host without naming it. (`s.live` already rejects non-JSON POSTs, blocking
   cross-site form posts.)
2. Machine exists, not removed, link online -> else 404 / 409 (`ErrOffline`).
3. **No reboot during an agent update.** Stored state `requested | downloading | applying` -> 409
   "agent update in progress; cancel it first" (a reboot mid-apply can leave the swapped binary un-committed).
   This ties A and B together: Cancel, then reboot.
4. **Busy-host guard.** `MachineInfo.Running + Queued > 0` -> 409 with the counts in the message unless
   `force:true` ("reboot anyway"). The UI shows the counts and a checkbox, so "Force reboot" really is forced
   only when the operator opted in.
5. **Cooldown / no stacking.** If a reboot state exists for the machine (below) and is younger than 2 min ->
   409 `ErrBusy` "reboot already in progress". Prevents double-click and reboot loops.
6. **Agent-side preflight** (root + tool present, above) is the last line; its error is returned to the panel
   verbatim.
7. **Audit.** Warn log from the handler: `component=panel operator=<operatorFrom(r)> machine force
   running queued`, plus a Warn from the manager on dispatch. (`operatorFrom` already reads the auth-proxy
   headers.)
8. Scope statement: this only ever dispatches to an agent over the channel. Rebooting the main server is out
   of scope. Residual risk, stated in the dialog: if an agent is co-hosted with the main server, rebooting it
   reboots that host. There is no reliable server-side way to detect co-location, so it is a copy warning only.

### Reboot window: what the panel shows
New in-memory `Manager.reboots map[string]*rebootState` (+ mutex), `rebootState{RequestedAt, SawOffline}`.
`MachineInfo` gains `Reboot *RebootState json:"reboot,omitempty"` = `{status, requested_at}` set in the same
place as `in.Update = ...` (`fleet.go:917`). Lifecycle, driven by the existing 1 s `poll()` (`fleet.go:845`):

| Condition | `reboot.status` | Panel |
|---|---|---|
| dispatched OK, agent still online | `rebooting` | chip "Rebooting..." (warn, clock icon) in the row's state cell; machine chip "reconnecting" stays but is explained |
| poll sees the link go offline | `rebooting` (`SawOffline=true`) | same chip; reconnecting is expected, not an alarm |
| link comes back online after `SawOffline` | entry deleted | chip disappears; toast "{id} is back online." (client detects the transition from `/ws/events`) |
| online for >3 min and never went offline | `not_observed` | chip warn "Reboot not observed" with title explaining the host may not have rebooted (check logs); cleared by next successful reboot or on page action "Dismiss" (reuses a tiny client-side clear; server entry expires after 10 more min) |
| offline >10 min since request | `overdue` | chip danger "No reconnect after 10 min" (icon + text, not colour alone) |

All transitions call `publishMachine` so the Machines page updates live. State is in-memory only (a server
restart forgets it; acceptable, the agent simply reconnects).

### Confirm dialog (reuses the stop/detach `dialog.dialog` pattern, `MachinesPage.jsx:2487-2525`)
A new `<dialog id="dlg-reboot">` (not the enroll one: that posts to `/api/enroll/...`). Terminal/hacker skin
unchanged; danger styling per `btn--danger`.
- Title: `Force reboot {id}`
- Body: "This reboots the whole host, not just the agent. Every running command and shell session on {id} is
  killed. The machine is unreachable for about 1-3 minutes; the agent reconnects by itself once the host is
  back up. Unsaved work on that host is lost."
- When `running + queued > 0`: a warning line "{n} command(s) running or queued on this machine" and a checkbox
  "Reboot anyway" (sets `force:true`; submit stays disabled until ticked).
- Field: "Type **{id}** to confirm" (`aria-invalid` on mismatch); submit disabled until it matches (server
  re-checks).
- Buttons: `Cancel` (initial focus) and `Reboot host` (`btn btn--danger`). Visible labels, no emoji.
- Toast on success: `Reboot requested for {id}. It will be offline for a minute or two.` On error, the server
  message is shown inside the dialog via the existing `StatusAlert` (so guard messages like "agent update in
  progress; cancel it first" are legible).

### Button placement
- Machines table row `td.actions`: a danger-tinted `icon-btn` with the existing `#i-bolt` glyph (a new
  `#i-power` would need `Icons.jsx`, not in `touches`), placed last and separated from the other icon buttons,
  `aria-label="Force reboot {id}"`, `title="Force reboot host"`. Shown for non-removed machines; `disabled`
  with a `title` reason when offline ("Agent must be online to reboot") or an update/reboot is in progress.
- Same action as an overflow-menu item "Force reboot..." (`MachinesPage.jsx:~2360` menu) for touch targets
  and discoverability.
- The token-enrolled table (Stop/Detach pair) is not given a reboot button: those machines also appear in the
  main table.

---

## C. Reconcile stale update status

### Where the agent's reported version lands
Two places update `registry.Machine.AgentVersion`:
1. `Manager.recordAgentVersion` (`internal/fleet/fleet.go:2111`) on every `agent-version` envelope. The agent
   sends it on every (re)connect (`worker.go:167`, `monitor.go:296`, `agentdial.go:247`) right *before* the
   updater's `onConnect` sends the update `ok` result (`update.go:230-267`). This is the trigger for the
   operator's scenario (agent restarted into 0.8.7, version reported, but the stored state is `failed`).
2. The `ok` branch of `recordAgentUpdateResult` (`update.go:346-356`); that path sets the state to `ok` itself,
   so it needs no reconcile.

### Reconcile helper (`internal/fleet/update.go`)
`func (m *Manager) reconcileUpdateVersion(id, ver string) bool` (returns whether anything changed):
under `updMu`, `cur := m.updates[id]`; nil -> return. Let `target := cur.TargetVersion` (fall back to
`m.ServerVersion()` if empty).

| stored status | reported `ver` | result |
|---|---|---|
| `failed` | `== target` | replace with `{RequestID, TargetVersion, Status:"ok", Error:"", UpdatedAt:now, progressAt:now}` |
| `failed` | `!= target` but `== ServerVersion()` | delete entry (agent is current by another route; the stale failure is meaningless) |
| `requested/downloading/applying` | `== target` | -> `ok` (the version is the truth; the agent's own `ok` result, with the same RequestID, will arrive right after and rewrites the identical state) |
| any in-progress | `!= target` | **untouched** |
| `ok` | any | untouched |
| `failed` | other | untouched (e.g. real `rolled back to previous version` failure keeps showing) |

After the lock is released: `publishMachine(id)` if changed, and an Info log
`agent update reconciled`, `machine`, `version`, `from`. Caller: `recordAgentVersion`, right after the
registry update and before the existing `m.publishMachine(n.id)` (so a changed state rides the same
publish; helper itself only publishes when `recordAgentVersion` did not, to avoid double events - simplest is
for the helper to return a bool and for `recordAgentVersion` to publish once).

### Why it does not race a genuinely new in-progress update
The reconcile keys on **version equality with the stored target**, never on "a report arrived":
- A new push dispatches `requested` with the *new* `TargetVersion` (T2). A concurrent report from the agent
  still on T1 gives `ver (T1) != target (T2)`: no match, state untouched. A report of T2 means the agent
  really is on T2 so flipping to `ok` is correct.
- `UpdateAgent` returns `noop` when `AgentVersion == target`, so a *new* request can never legitimately be
  open for a target the agent already reports; the table above cannot clobber such a request.
- Rollback is protected: a failed update that rolled back reports the *old* version, which does not equal the
  target, so `failed: rolled back to previous version` is preserved.
- Everything is under one `updMu` critical section (read-compare-write), and publishing happens after unlock,
  like `sweepStalledUpdates` (`update.go:111`), so there is no lock inversion and no TOCTOU between the compare
  and the write.
- Cancel (A) and reconcile compose: cancel deletes the entry, so reconcile has nothing to act on.

### Second trigger: a sweep-time reconcile (existing stale entries + missed reports)
The operator's screenshot is an already-stale entry; the report-driven path only fixes it at the next
reconnect. Add `func (m *Manager) reconcileUpdates()` called from `poll()` (`fleet.go:845`) **immediately
before** `sweepStalledUpdates(time.Now())`: snapshot ids under `updMu`, read `Registry.Get(id).AgentVersion`
outside the lock, then apply `reconcileUpdateVersion` per id. Two benefits: stale entries clear within 1 s of
deploy/reload without a reconnect, and an in-progress entry whose version already matches is flipped to `ok`
*before* the sweep can fail it. The sweep itself and `AgentUpdateStallTimeout` are not touched (out of
scope respected); the reconcile is purely additive in front of it.

---

## Tests (group `server`)

- `internal/fleet/update_test.go`: `CancelAgentUpdate` clears `requested/downloading/applying/failed` and
  publishes; `noop` when empty; works on an offline machine; late `downloading`/`failed` for the canceled
  request are dropped, late `ok` is accepted; immediate `UpdateAgent` after cancel dispatches. Reconcile:
  `failed` + report == target -> `ok`; `failed` + report == ServerVersion != target -> cleared; in-progress
  with target T2 and report T1 untouched; `failed: rolled back` with old version untouched; poll-time
  reconcile flips a stale failed entry before the sweep runs; existing sweep tests unchanged.
- `internal/agent/reboot_test.go` (new): fake `HostRebooter`; reboot dispatch acks `OK`/`rebooting` first,
  then calls `Reboot` after `rebootDelay`; `CanReboot` error is returned as `res.Error` and `Reboot` is not
  called; controller without `HostRebooter` -> "not supported"; command-table test for
  linux/darwin/other using the injected runner (no real reboot, ever).
- `internal/fleet` (new `reboot_test.go`): guards (confirm mismatch, offline, update in progress, busy without
  force, busy with force ok, cooldown), reboot-state lifecycle (rebooting -> offline -> online clears;
  not_observed; overdue) with an injected clock.
- `internal/panel/machines_test.go`: cancel and reboot routes (status codes 200/400/404/409, JSON body shape,
  audit not required).
- Bundle rebuilt via the repo script; `gofmt`/`go vet`/`go build`/`scripts/build.sh` and
  `scripts/test.sh server` green. No test ever executes a real `systemctl reboot` (runner is always
  injected).

## Files to change in the build phase

In `touches`:
- `internal/fleet/update.go` - `CancelAgentUpdate`, `reconcileUpdateVersion`, `reconcileUpdates`, tombstone
  guard in `recordAgentUpdateResult`, `UpdateAgent` clears tombstone.
- `internal/fleet/fleet.go` - Manager fields (`updCanceled`, `reboots`, mutex) + init; `MachineInfo.Reboot`
  + fill next to `in.Update`; `reboot` in the `ServiceControl` action whitelist; `poll()` calls
  `reconcileUpdates()` and tracks reboot offline/online; `recordAgentVersion` calls the reconcile.
- `internal/channel/envelope.go` - `ServiceActionReboot` constant + comments.
- `internal/panel/api.go` - `Backend` gains `CancelAgentUpdate` and `RebootHost`; two routes.
- `internal/panel/machines.go` - `cancelAgentUpdate` and `rebootMachine` handlers.
- `internal/fleet/update_test.go`, `internal/panel/machines_test.go`, (`internal/agent/agent_test.go` only if
  an existing fake needs a hook; new tests go in new files).
- `web/src/pages/MachinesPage.jsx` - `VersionCell`/drawer Cancel/Retry/Dismiss, reboot button + menu item,
  reboot dialog, reboot chip in the state cell, toasts.
- `web/assets/dist/app.js`, `web/assets/dist/app.css` - rebuilt bundle (CSS only if a new class is needed;
  prefer existing `btn--danger`/`chip--warn`/`chip--danger`).

New files (free by default):
- `internal/agent/reboot.go` - `HostRebooter`, `osServiceController.CanReboot/Reboot`, `rebootDelay`.
- `internal/fleet/reboot.go` - `RebootHost`, `rebootState`, guards, poll hooks.
- `internal/agent/reboot_test.go`, `internal/fleet/reboot_test.go`.

NOT needed with the recommended transport (listed in `touches` but left unchanged): `internal/agent/monitor.go`,
`internal/agent/agentdial.go` (all runtimes already call the shared `handleServiceControl`).

## Touches request (needs supervisor action before the build phase)

Add **`internal/agent/servicecontrol.go`** to `touches` (one `case` in `handleServiceControl`). If the
supervisor prefers not to widen `touches`, the fallback is a new envelope type, which instead requires
`internal/agent/worker.go` (worker dispatch, `worker.go:195`) in `touches`, plus the weaker old-agent
behaviour described under B. Either way one file outside the current list is unavoidable because the worker
agent's handling lives outside the list.

## Open points for the supervisor (none block the design)

1. Agent-side abort of an in-flight download is deliberately deferred (see A). Confirm.
2. `not_observed` / `overdue` thresholds (3 min / 10 min) are my defaults; adjust if you prefer.
3. Reboot button uses the existing `#i-bolt` glyph to stay inside `touches`.
