---
id: T-0121
title: live-machine-push-client-consume
state: merged           # draft | ready | running | blocked | review | changes | merged | closed
touches: [web/src/hooks/useMachines.js, web/src/hooks/useMachineDetails.js, web/src/pages/MachinesPage.jsx]
tests: []
after: [T-0120]
shares: {}
model: {codex: "gpt-6.1-sol high"}
operator_check: "With two browsers open on Machines: a machine being enrolled, permanently deleted, or having its watchdog groups changed, and a command starting/finishing, all reflect in the other browser within ~1 s without a manual reload; opening a row's ⋮ menu no longer makes live updates disappear, and the menu stays on (or cleanly closes with) its row as the list updates."
---

## Why
P1 (T-0120, merged) made the server broadcast a `machine` event (or the `machine_removed` tombstone)
for every visible machine-state change. The client does not yet consume that push correctly:
`useMachines` **ignores** an event for an id it hasn't already listed (`idx === -1 → return prev`),
has **no handler at all** for `machine_removed`, and **drops** pushed upserts while a row's ⋮ menu is
open (the handler is gated by `!pausedRef.current`); the online/offline tiles only move on a GET.

This is **P2 of 3** (design: *keep one bootstrap `GET` + recovery `GET` + one slow safety poll; drop
the per-event fan-out and the fast 15 s timers in P3*). **P2 makes the client apply the push
correctly and loss-free WHILE the existing fetches/timers stay in place as a safety net.** Because
that net is still active, a transient out-of-order between a full `GET` and a per-row push is
**eventually corrected** by the retained, unpaused periodic polling (as long as successful GETs keep
arriving) — these are scheduling intervals, not strict recovery deadlines (a delayed stale GET can
land after a corrective poll and is then fixed by a later successful poll). So the **robust GET↔push
ordering reconciliation is intentionally deferred to P3**, which is where it becomes necessary (P3
removes the net). **Frontend only. Implement directly** (consume/data-flow logic, no visual sample).

## What to build
**Frontend only. Keep every existing fetch, `refreshSoon`, and 15 s timer** (P3 removes them). This
task only makes push consumption correct, loss-free, and menu-safe.

1. **`useMachines.js` — apply the push as the live source of truth.**
   - **Insert unknown ids.** In the `msg.type === 'machine'` handler, when the pushed machine's id is
     not already listed (`idx === -1`), **append** it instead of returning `prev` unchanged. (Do not
     reproduce the server's decommissioned-last sort — the GET/slow poll reconciles ordering.)
   - **Handle `machine_removed`.** Add a branch for `msg.type === 'machine_removed'`: remove the row
     whose `id === msg.on`.
   - **Never drop a push while paused.** Today the upsert is gated by `!pausedRef.current`, so pushes
     are lost while a row menu is open; tombstones have no handler so they are ignored always. Apply
     **both** upserts and removals to `machines` **regardless of `pausedRef`**. (`pausedRef` keeps its
     meaning for the network `refresh()` per item 4.) Use **functional `setMachines` updaters** so
     consecutive pushes compose correctly.
   - **Keep the online/offline tiles live.** Derive the four count fields
     (`workers`, `workers_online`, `monitors`, `monitors_online`) from the **current accepted
     `machines` set**, recomputed **both** when a push changes `machines` **and** after a `GET`
     completes — so the four counts always reflect the currently accepted `machines` array (an
     independently stale GET summary cannot disagree with it). A temporary regression caused by
     accepting a stale `machines` snapshot is the deferred ordering race (P3), not addressed here.
     Rules (match the server `Summarize`, `internal/fleet/fleet.go:977`): skip
     `removed` machines; by `role` count `worker`/`monitor`; count `state === 'online'` for the
     "online" tallies. Take `needs_attention`, `disk_warn`, `disk_critical`, `monitors_stalled` from
     the `GET` summary unchanged (refreshed by the slow poll) — do not reimplement those lists.
   - **React correctness:** do not mutate refs or call the summary setter *inside* a `setMachines`
     updater; compute counts from the next machines array in a separate, deterministic step. No new
     ordering/generation machinery is added here (that is P3).

2. **`useMachineDetails.js` — react to removal of the open machine.**
   - **Handle `machine_removed`.** When `msg.type === 'machine_removed'` and `msg.on === machineId`,
     set `notFound = true`, clear `watchdog`, and set a "gone" message on `error` (so the drawer's
     missing-machine banner — which uses `error || fallback`, `MachinesPage.jsx:743` — does not show a
     stale earlier error). Treat it like the existing 404 path.
   - **Leave the top-level `watchdog` object as a fetch.** It is NOT part of `MachineInfo`
     (`internal/panel/machines.go:18` wraps a separate `watchdog`; `MachineInfo` at
     `internal/fleet/fleet.go:175` embeds `registry.Machine` whose `watchdog_state`/`groups` are at
     `internal/registry/registry.go:140`). Keep loading it via `GET /api/machines/{id}` + the
     `/ws/watchdog`-triggered refresh exactly as today.
   - Do **not** add per-request ordering here — that is P3 (see Out of scope). Keep the existing
     `activeIdRef` guard as-is.

3. **`MachinesPage.jsx` — keep the ⋮ menu correct as the list updates live.** Now that pushes apply
   while the menu is open, rows can change, move, or disappear. The menu anchor is measured once
   (`MachinesPage.jsx:1854`) and reused from stored coordinates (`:2640`), and the menu renders only
   when `openMenu && activeMenuMachine` (`:2635`), where
   `activeMenuMachine = openMenu ? machines.find((m) => m.id === openMenu.id) : null` (`:1892`).
   Required behaviour:
   - **Close the menu when its row leaves the rendered table** — i.e. when the machine is removed
     (`machine_removed`) or no longer in the **filtered** list the table renders
     (`filteredMachines`, `MachinesPage.jsx:1502`). (`activeMenuMachine` being recomputed to a new
     object each render is fine — do NOT close merely because its object identity changed.)
   - **Keep the menu aligned to its row** when rows above it move/resize: reposition against the
     actual rendered row button rather than only the once-measured coordinates (e.g. recompute from
     the row element, or close on a layout change the existing scroll-dismissal at `:1410` doesn't
     cover). A clean minimal approach is acceptable; the bar is "the menu never floats detached from
     its row."

4. **Safety refresh must not be suppressed indefinitely by an open menu.** Keep
   `setRefreshPaused(Boolean(openMenu))` for the **event-driven** `refreshSoon` if you wish, but the
   **periodic 15 s safety `refresh()` must still run while a menu is open** (today `refresh()` returns
   early when `pausedRef` is set, so a held-open menu suppresses all polling/recovery). Make the
   periodic/recovery path bypass the pause; pushes already keep rows live regardless.

## Out of scope
- **The robust GET↔push ordering reconciliation** (per-id sequencing so a stale `GET` cannot
  overwrite/resurrect/starve pushed rows; request supersession for overlapping GETs; drawer
  request-ordering). **Deferred to P3**, where it is required because P3 removes the fast fetches. In
  P2 the retained, unpaused periodic polling eventually corrects any such race once a later successful
  GET lands (scheduling intervals, not strict deadlines). Do not
  build a generation/sequence engine in P2.
- **Removing any fetch, `refreshSoon`, or timer** — P3.
- **Any server/Go change** — P1 shipped the broadcasts; do not touch `internal/`, `cmd/`, the
  `/ws/events` protocol, or add a wire revision number.
- **Stall/heartbeat detection** — covered by the slow safety poll (kept through P3); do not add one
  or change `events.jsx` (it already forwards every parsed message generically, so `machine_removed`
  reaches consumers unchanged).
- The decommissioned-last **sort** and the attention/disk/`monitors_stalled` lists — left to the GET.

## Done means
- A pushed `machine` for an unlisted id inserts the row; `machine_removed` for a listed id removes it
  — no manual reload.
- No pushed upsert/removal is lost while a row's ⋮ menu is open.
- The ⋮ menu never floats detached from its row as the list updates, and closes cleanly when its row
  leaves the rendered (filtered) table.
- The online/offline tiles always reflect the currently accepted machines array after pushes and
  GETs (a stale-snapshot regression is the P3-deferred race); attention/disk/
  stalled lists still come from the GET.
- The detail drawer reacts to `machine_removed` for its id (shows a gone message, clears watchdog);
  the top-level `watchdog` object is still fetched.
- The 15 s safety refresh still runs while a menu is open.
- `npm --prefix web run build` succeeds (and `npm --prefix web run lint` if the repo lints JS). No Go
  file changed; no fetch/timer removed.

## Facts this brief relies on
- `useMachines` (`web/src/hooks/useMachines.js`): GET + wholesale `setMachines(r.data.machines)` at
  `:32-53` (503 branch clears machines/summary at `:36-42`); `refreshSoon` 150 ms at `:55-61`; initial
  fetch + 15 s interval at `:63-73`; the `machine` handler gated by `!pausedRef.current` (`:78`),
  **returns `prev` for an unknown id** (`:81`), replaces a known row (`:83`), then `refreshSoon()`
  (`:87`); **no `machine_removed` branch exists**; `setRefreshPaused` sets `pausedRef.current` (`:94`).
  Summary shape `:5-13`.
- `useMachineDetails` (`web/src/hooks/useMachineDetails.js`): GET guarded only by `activeIdRef`
  (`:35-62`); 15 s interval `:87`; `machine` handler sets `fetchedMachine` for the matching id +
  `refreshSoon` (`:97-111`); `/ws/watchdog` subscription `:116-156`; `maxTimestampMs` arbitration
  `:5-15`; **404 → `notFound`, and the `machine` memo returns `listMachine || fetchedMachine`**
  (`:41-45`, `:158-166`, esp. `:160`). No `machine_removed` branch exists.
- `MachinesPage` (`web/src/pages/MachinesPage.jsx`): `useMachines` incl. `setRefreshPaused` (`:1208`);
  `openMenu` state (`:1256`); `setRefreshPaused(Boolean(openMenu))` effect (`:1308-1311`); menu anchor
  measured once (`:1854`) and used via stored coords (`:2640`); `activeMenuMachine` (`:1892`); menu
  rendered only when `openMenu && activeMenuMachine` (`:2635`); scroll dismissal (`:1410`); the
  rendered rows come from `filteredMachines` (`:1502`); missing-machine banner uses `error || fallback`
  (`:743`).
- `events.jsx` forwards every parsed message to listeners generically and fires reconnect listeners
  (`web/src/lib/events.jsx:24-39`) — `machine_removed` reaches consumers with no change.
- P1 wire contract (merged): `{"type":"machine","machine":{...}}` and
  `{"type":"machine_removed","on":"<id>"}` on `/ws/events` (`internal/panel/ws.go:70-75`).
- Note (documented limitation, not fixed here): P1 added no wire revision/sequence; the server
  captures a snapshot before publishing and the bus serializes publication, not capture
  (`internal/fleet/fleet.go:902`, `internal/fleet/bus.go:81`), so push-vs-push delivery order is not a
  guaranteed server-mutation order. The frontend guarantees application in delivery order; the slow
  poll reconciles. The full treatment lands in P3.

## Notes for the doer
- Read `AGENTS.md` and `workflow/rules/enforced.md` first. Frontend only; stay within `touches`. Stop
  on any hook refusal. If any cited file/line/symbol does not match, STOP and report.
- Implement directly (no UI sample). Preserve all existing fetches/timers. Use functional state
  updaters; keep count derivation out of the state-updater callback.
- Self-check: `npm --prefix web run build` (and lint if present). No JS unit-test group exists in
  `project.yml`; rely on build + careful reading. Record results in `log.md`.
- Append a `log.md` entry ending in the `wf:` footer; commit inside `touches`. Author
  `mohammadali-al <bierellow@gmail.com>`, trailer `Co-Authored-By: Claude Opus 4.8 <noreply@anthropic.com>`.
  Do NOT merge, push, or change `state:`. Supervisor owns review, state, and merge.
