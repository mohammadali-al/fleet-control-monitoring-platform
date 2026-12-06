---
id: T-0122
title: live-machine-push-stop-redownloading
state: ready            # draft | ready | running | blocked | review | changes | merged | closed
touches: [web/src/hooks/useMachines.js, web/src/hooks/useMachineDetails.js, web/src/lib/events.jsx, web/src/pages/MachinesPage.jsx]
tests: []
after: [T-0121]
shares: {}
model: {codex: "gpt-6.1-sol high"}
operator_check: "The Machines list and the machine-detail drawer no longer fire a /api/machines (or /api/machines/{id}) request on every live event or every ~15 s; each fetches once on open, once when the websocket (re)connects, and then only on a slow (~30 s) safety poll — yet rows, counts, the drawer, enroll/delete/groups and command counts still update live. Deleting a machine in one browser removes it from another and it does not briefly reappear. (The token-enrolled table keeps its own refresh — unchanged.)"
---

## Why
P1 (T-0120) + P2 (T-0121) made the server push every visible machine change and the client apply it
correctly — but the **fast HTTP re-downloading is still running as a safety net**: `useMachines` and
`useMachineDetails` each poll every **15 s**, and each fires a **150 ms debounced full refetch** when
a relevant `machine` event arrives (the list on a `machine` event, the drawer on a matching or
payload-less `machine` event — NOT on `machine_removed`). This task **removes that redundant
re-downloading** (the original goal) and keeps only a thin safety net.

Removing the net makes the previously-masked **GET↔push ordering races real**, so this task MUST also
add reconciliation that keeps the push authoritative (these races were confirmed as the open gap by
the P1+P2 end-to-end verification). Design (Option 1): **keep one bootstrap `GET` on mount + a recovery
`GET` on websocket (re)connect + ONE slow (~30 s) safety poll per active hook; drop the per-event
refetch fan-out and the fast 15 s timers.** **Frontend only.**

## What to build
**Frontend only. Implement directly** (data-flow logic, no UI sample).

### 1. `useMachines.js` — stop fan-out/fast-poll; reconcile the list GET against pushes
- **Remove the per-event fan-out:** delete the `refreshSoon()` call from the `machine` event handler
  (line 103) and remove the now-unused `refreshSoon`/`debounceRef` (used nowhere else here).
- **Replace the fast 15 s poll with one slow safety poll.** In the mount effect (lines 79-89) change
  the `setInterval` period (line 84) from `15000` to **~30000 ms**. Keep `ignorePause: true`, keep the
  `setTick` (relative "ago" labels), keep the initial `refresh({ignorePause:true})` (bootstrap) and
  the reconnect callback `() => refresh({ignorePause:true})` (recovery).
- **Reconcile the GET against pushes** so a stale/overlapping/destructive response cannot overwrite,
  resurrect, or starve pushed rows. Sequence state is all `useRef`, mutated **synchronously** in the
  event handlers:
  - `seqRef` (monotonic) + `touchRef` (`Map<id, seq>`): on **every** push — both a `machine` upsert
    and a `machine_removed` — do `const s = ++seqRef.current; touchRef.set(id, s)` together with
    applying it to `machines`.
  - `reqRef` (monotonic) + `appliedReqRef`: in `refresh()`, **before any state change**, capture
    `const myReq = ++reqRef.current` and `const issued = seqRef.current`. After the `await`, apply
    **any** outcome (success, 503, `!r.ok`) only if `myReq > appliedReqRef.current`; then set
    `appliedReqRef.current = myReq`. A superseded response (incl. a stale **503**) is dropped so it
    cannot erase newer rows. (The existing `pausedRef`/`ignorePause` early-return stays, before the
    request id is issued.)
  - **Success branch — merge, don't replace.** Replace the line-66 wholesale
    `setMachines(Array.isArray(r.data.machines) ? r.data.machines : [])` with a per-id merge of the
    normalized GET array `g` (keep the `Array.isArray(...) ? ... : []` normalization):
    - id present in `g`: if `touchRef.get(id) > issued` (pushed since issue) → ignore g's copy (keep
      the current row if still listed; if it was removed by a newer push, do **not** re-add it); else
      take g's copy. (A missing `touchRef` entry means "untouched", sequence `0`; `> issued` is the
      correct test, equality is GET-authoritative.)
    - id currently listed but absent from `g`: if `touchRef.get(id) > issued` → keep it; else drop it.
    - Then **prune** `touchRef` entries with `seq <= issued`.
  - **React-safety (required):** after the await + supersession check, snapshot the normalized GET
    array `g` and an **immutable** protected-id set (ids with `touchRef.get(id) > issued`) into plain
    locals, THEN do the merge **inside** the functional `setMachines(prev => …)` using `prev` as the
    authoritative current list plus those immutable locals — never read/mutate/prune a ref inside the
    updater, and never alias the mutable `touchRef` into an updater React may replay. Advance
    `appliedReqRef` and prune `touchRef` (entries `seq <= issued`) **outside** the updater (before it).
  - `summary` (`fetchedSummary`) and `serverVersion` still come from the GET success branch (the
    `useMemo` at 33-46 overlays live counts from `machines`).

### 2. `useMachineDetails.js` — stop fan-out/fast-poll; order the drawer
- **Slow the poll / drop the machine fan-out:** change `setInterval(refresh, 15000)` (line 87) to
  **~30000 ms** (slow safety poll — the top-level `watchdog` object is fetch-only, so a slow poll is
  retained). Remove the `refreshSoon()` call from the **`machine`** event handler (line 113) so a push
  no longer refetches (the push already sets `fetchedMachine` at 110). **KEEP `refreshSoon` for the
  `/ws/watchdog` subscription path** (its handler at ~line 148 must still refetch the non-pushed
  `watchdog` object).
- **Order every response** so stale/overlapping GETs cannot corrupt the drawer. Use **three refs**
  (all `useRef`, mutated synchronously):
  - `reqRef`/`appliedReqRef` (request supersession) + `floorRef` (rejection floor). In `refresh()`,
    capture `const myReq = ++reqRef.current` at the start. After the `await`, **drop the whole
    response** (apply nothing: not `fetchedMachine`, `notFound`, `watchdog`, `serverVersion`, `error`,
    nor `loading`) if `myReq <= Math.max(appliedReqRef.current, floorRef.current)`; otherwise set
    `appliedReqRef.current = myReq` and proceed. (The `activeIdRef` id-match check at line 39 stays as
    an early guard.)
    - **`floorRef` is bumped to `reqRef.current` BEFORE a new GET is issued at every selection
      boundary** — i.e. in the `machineId`-change effect (both when switching to a new id and when
      `machineId` becomes null/close) — **and on a `machine_removed` for the active id**. This
      wholesale-rejects any still-in-flight response issued at or before that boundary, fixing the
      A→B→A cycle (the returning A1 has `myReq <= floorRef`) and preventing a pre-tombstone 200 from
      restoring a just-deleted machine's existence OR watchdog.
  - `existGenRef` (bumped on a `machine` push that sets `fetchedMachine`, AND on a `machine_removed`
    for the active id): gates ONLY the **existence/machine fields**. Apply the success branch's
    `fetchedMachine`/`notFound=false` **and** the 404 branch's absence side-effects
    (`notFound=true`, the "no longer in the registry" error, and the `setWatchdog(null)` clear) only
    if `existGenRef` is unchanged since the GET was issued. If a push/tombstone bumped it, skip those
    existence side-effects — a newer push/tombstone is authoritative (this closes the "old 404 after a
    machine upsert tears down an existing drawer" hole, and keeps a newer push from being reverted).
  - **A successful GET's `watchdog` object + `serverVersion` are NOT gated by `existGenRef`** (gating
    them there would starve the watchdog object whenever a benign machine push overlaps the GET, and
    `/ws/watchdog` won't subscribe without a truthy `watchdog` — line 123-125). They apply whenever the
    response passes the `reqRef`/`floorRef` wholesale check above; the tombstone/selection cases are
    already covered because those bump `floorRef` (wholesale drop), so no separate invalidate ref is
    needed. (`serverVersion` drives the drawer's update button at `MachinesPage.jsx:845-855`, so its
    ordering matters — the wholesale check handles it.)
- Keep the P2 `machine_removed` handling (notFound + gone message + clear watchdog) and the mount/
  reconnect `refresh()`.

### 3. `events.jsx` — resync on the `hello` of every connection (not `onopen`)
- The server accepts the socket, THEN subscribes to the bus, THEN sends `{"type":"hello"}`
  (`internal/panel/ws.go:115,123,125`). So firing recovery on `ws.onopen` (lines 24-30, gate line 25,
  call line 28) can race a mutation that happens between accept and subscribe. Instead, in
  `ws.onmessage` (lines 32-40), when a parsed message is `{type:"hello"}`, fire the reconnect/resync
  listeners **once per connection** (first connection included), and still forward other messages to
  `eventListeners` (line 39 — `hello` itself may be forwarded or swallowed; hooks ignore unknown
  types). Remove the `onopen` `if (again)` firing so recovery dispatches exactly once per connection,
  on `hello`. Update the doc comment + the `subscribe(onEvent, onReconnect)` wording (lines 59-66) to
  "(re)connect/resync on hello". (Hooks already pass a recovery `GET` as that callback; bootstrap +
  this recovery intentionally produce two requests — both hooks' supersession handles either arrival
  order.)

### 4. `MachinesPage.jsx` — menu focus nit only
- The menu's open effect focuses the first `[role="menuitem"]` (lines ~1416-1417) in the effect keyed
  on `[openMenu]` (dep at ~1425); the P2 reposition `useLayoutEffect` (~1528-1540, state update 1538)
  updates `openMenu` top/left, re-running that effect and bouncing focus to the first item on every
  live update. Make the initial focus run only when the menu first opens for a row — e.g. key the
  focus step on `openMenu?.id` instead of the whole `openMenu`, or guard it so a pure reposition does
  not re-focus. Do not otherwise change the P2 menu behaviour.

## Out of scope (explicit exceptions — do NOT change these)
- **Any server/Go change.** The push contract is unchanged; there is no wire revision/epoch field. (A
  separate supervisor commit adds the end-to-end push regression test; not part of this task.)
- **The token-enrolled table.** `MachinesPage.jsx` independently polls `/api/enroll/machines` on a
  15 s interval + 300 ms debounce + per-`machine`-event (lines ~1313-1341, 1367). **Leave it exactly
  as-is** — this task only touches the main machine list/drawer polling.
- **Action-triggered machine GETs** in `MachinesPage.jsx` (e.g. ~1618, ~1839, ~3082-3083) are
  user-action refreshes, not standing polls — **leave them as-is**.
- **Other pages' own machine refreshes — do NOT touch.** `CommandsPage.jsx` (~line 526) keeps a 200 ms
  machine-list refresh after one-shot command events, and both `CommandsPage.jsx` and
  `TerminalPage.jsx` (~line 479) register their own reconnect machine-refresh via `useEvents`
  alongside `useMachines`. They are outside `touches` and stay as-is. NOTE the one intended
  side-effect of the `events.jsx` change: firing resync on `hello` dispatches to **all** registered
  reconnect listeners, so those routes will now also do their recovery GET on the first connection
  (previously reconnect-only). That is a bounded one-extra-GET-per-connection change, is acceptable,
  and must not be "fixed" by scoping the dispatch — the first-connect recovery is the whole point.
- A server revision/epoch protocol or a global machine store (the heavier design the operator
  declined). The client guarantees delivery-order application + the safety poll as authority.
- Watchdog/evidence/monitor sockets; the top-level machine-detail `watchdog` object (still fetched);
  attention/disk/`monitors_stalled` lists (still from the GET).

## Done means
- In `useMachines` and `useMachineDetails`: **no** `/api/machines(/{id})` request per pushed event and
  **no** 15 s poll remain; each fetches on mount (bootstrap), on websocket connection via `hello`
  (recovery, first connection included), and on a single ~30 s safety poll. The drawer keeps
  `refreshSoon` only for `/ws/watchdog`.
- A stale, overlapping, or destructive (503) GET never overwrites, resurrects, or starves a pushed
  row: deleting a machine in one browser removes it in another and it does not reappear; an
  inserted/updated row is not clobbered by an in-flight older GET; a quiet machine present only in the
  GET still appears; a stale 503 does not wipe newer rows.
- The drawer never has its `notFound`/machine state reverted by an older same-id GET, the delayed-200-
  vs-404 race is fixed, and the watchdog object still loads when ordinary machine pushes overlap the
  GET (no starvation).
- A change between the bootstrap GET and the subscription is reconciled by the `hello` recovery.
- Opening/repositioning the ⋮ menu no longer steals keyboard focus on every live update.
- `npm --prefix web run build` succeeds (and lint if present). No Go file changed; no new fast timer.

## Facts this brief relies on
- `useMachines.js`: `refresh({ignorePause})` GET; success replaces the list at line **66** with
  `setMachines(Array.isArray(r.data.machines) ? r.data.machines : [])`; 503 branch `setMachines([])`
  etc. at `:52-58`; `!r.ok` at `:60-62`; `refreshSoon` 150 ms `:71-77`; mount effect with
  `refresh({ignorePause:true})` + `setInterval(…,15000)` (period at line 84) `:79-89`; `machine`
  handler insert-unknown/replace-known then `refreshSoon()` `:91-103`; `machine_removed` filter
  `:104-106`; recovery callback `() => refresh({ignorePause:true})` `:108`; live-count `useMemo`
  `:33-46`; `pausedRef`/`ignorePause`/`setRefreshPaused` `:30,49,111-113`.
- `useMachineDetails.js`: `refresh()` guarded only by `activeIdRef` `:35-62` (404→notFound `:41-45`,
  503 `:47-52`, success sets `fetchedMachine`/`watchdog`/`serverVersion` `:57-61`); `refreshSoon`
  `:64-70`; mount effect `refresh()` + `setInterval(refresh,15000)` `:86-87`; `machine_removed`
  handler (notFound/gone/clear-watchdog) `:100-106`; `machine` push sets `fetchedMachine` then
  `refreshSoon()` `:108-114`; recovery is a conditional callback `() => { if (machineId) refresh(); }`
  `:116-118`; `maxTimestampMs` `:5-15`; the `/ws/watchdog` subscription (separate effect) needs a
  truthy `watchdog` to subscribe (`:123-125`) and calls `refreshSoon` on watchdog events (~`:148`).
- `events.jsx`: single `/ws/events` socket; `ws.onopen` fires `reconnectListeners` only when
  `attempt > 0` (`:24-30`, gate `:25`, call `:28`); `ws.onmessage` parses + forwards every message
  (`:32-40`, forward `:39`); `subscribe(onEvent,onReconnect)` registers/cleans both sets (`:59-66`).
  Server sends `{"type":"hello"}` after subscribing (`internal/panel/ws.go:115,123,125`).
- `MachinesPage.jsx`: menu open effect focuses first `[role="menuitem"]` (~`:1416-1417`), dep
  `[openMenu]` (~`:1425`); P2 reposition `useLayoutEffect` (~`:1528-1540`, state update `:1538`);
  `serverVersion` drives the drawer update button (`:845-855`); token-enrolled table polling
  (`:1313-1341`, per-event `:1367`); action-triggered machine GETs (~`:1618`, `:1839`, `:3082-3083`).
- P1 wire contract: `{"type":"machine","machine":{...}}`, `{"type":"machine_removed","on":"<id>"}`;
  `eventMsg` has no revision field (`internal/panel/ws.go:42`).

## Notes for the doer
- Read `AGENTS.md` and `workflow/rules/enforced.md` first. Frontend only; stay within `touches`. Stop
  on any hook refusal. If any cited file/line/symbol does not match, STOP and report.
- The reconciliation is the crux. **All sequence/request/gen state is `useRef`, mutated synchronously
  in the event handlers and in `refresh()` — never inside a `setState` updater. Snapshot the needed
  touch/protected-id data into immutable locals BEFORE the functional updater; keep watermark bumps
  and pruning outside it.** Prefer a small pure helper for the list merge.
- Documented limitations (state in `log.md`, do not try to fix): (a) with no wire revision, two
  concurrent server pushes for the same id are applied in delivery order, which may not equal true
  server-mutation order — the safety poll reconciles a given id **only when a successful GET for it is
  later accepted without a newer push protecting it** (conditional eventual recovery, not an
  unconditional 30 s bound); (b) `touchRef` pruning bounds memory during successful recovery, but not
  during indefinite GET failure with many new ids (acceptable: failure is transient; note it).
- Self-check: `npm --prefix web run build` (and lint if present). No JS unit-test group exists; rely
  on build + careful reading. Record results in `log.md`.
- Append a `log.md` entry ending in the `wf:` footer; commit inside `touches`. Author
  `mohammadali-al <bierellow@gmail.com>`, trailer `Co-Authored-By: Claude Opus 4.8 <noreply@anthropic.com>`.
  Do NOT merge, push, or change `state:`. Supervisor owns review, state, merge.
