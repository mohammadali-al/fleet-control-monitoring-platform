---
id: T-0117
title: monitor-live-server-time-and-progressive-load
state: merged            # draft | ready | running | blocked | review | changes | merged | closed
touches: [web/src/hooks/useMonitor.js, web/src/pages/MonitorPage.jsx, web/src/lib/monitorChart.js, web/assets/dist/app.js]
tests: [server]
after: [T-0116]
shares: {}
model: {claude: "sonnet high"}
operator_check: "In Monitor > Live, opening the panel from a machine whose clock does NOT match the server still shows the live chart — it no longer sits on 'Waiting for results from the monitor agents' / 0 lines when data is actually arriving. On open, the last 60 s paints immediately, older history fills in afterward, and the page no longer re-downloads the whole 10-minute window every ~30 s (only a small recent catch-up). Pause, Return-to-live, the 60 s / 10 min switch, and the command overlays behave exactly as before."
---

## Why
Two linked defects in the Monitor live view, both in the client load/render path:

1. **A wrong viewer clock blanks a view that has data.** The live window and the 10-min
   retention are anchored to the **browser's** `Date.now()`, while probe-point timestamps carry
   **server** time. When the viewing machine's clock differs from the server by more than the
   window (~60 s), every point falls outside `[now-60s, now]` and is filtered out, so the chart
   shows "Waiting for results from the monitor agents" / 0 lines even though
   `GET /api/monitor/live` returned populated `series`. (Confirmed live: the panel works only on
   the machine that also runs the agent, because there the browser and agent share one clock.)
2. **Immutable history is re-fetched wastefully.** The fetch/retention window is pinned to 600 s
   (`MonitorPage.jsx:294`), so every resync — the 30 s fallback, each websocket reconnect, each
   tab-visible, each `/ws/events` refresh — re-pulls the **entire** last 600 s. Past samples never
   change, so this is pure waste, and first paint is tied to the 600 s response instead of the 60 s
   the user actually sees first.

Fix both client-side: anchor the live clock to **server time**, and load progressively (visible
window first, then live, then a one-time background backfill), with resyncs fetching only the
recent tail.

## What to build
**Frontend only. No backend / API / websocket-protocol change.** The server already returns its
own clock as `now` (`internal/panel/monitor.go:260`), and the tail resync reuses the existing
`?window=` parameter — no new `since` endpoint. All work is in the hook, the page, and one pure
helper.

### Part A — anchor the live clock to server time
1. **Track a server-time reference** in `useMonitor`. Each time a snapshot arrives in `loadLive`
   (`web/src/hooks/useMonitor.js:103-104`, where `snapNowMs = d.now`), record both the server time
   and the client instant it was received, e.g. a ref `serverClockRef = { serverNowMs, recvClientMs }`
   (`recvClientMs = Date.now()`). Provide a `serverNow()` that returns
   `serverNowMs + (Date.now() - recvClientMs)` — the server clock advanced by real elapsed time.
   Before the first snapshot (`serverNowMs` 0 / falsy) it must fall back to `Date.now()`.
   - Put the arithmetic in a **pure, unit-testable helper** in `web/src/lib/monitorChart.js`
     (e.g. `serverNowFrom(ref, clientNowMs)` → anchored now, or `clientNowMs` when the ref is empty)
     and unit-test it in `web/src/lib/monitorChart.test.mjs`.
2. **Derive `renderNow` from the server-anchored now** in `MonitorPage.jsx` instead of `Date.now()`
   (`:403-408`). Keep the existing "advance only on render ticks, stable between ticks" behaviour
   (recompute on `renderTick` / `win` / `paused` change via `nowRef`) and keep `frozen ? frozen.now`
   for Pause. This single change fixes the viewport (`liveViewport`, `:414`), the window filter
   (`:459-460`, `:470`), the retention trim (`:460`, `:468`) and `retainedExtent` (`:413`), since all
   read `renderNow`.
3. **Anchor the hook-side cutoffs to server time too** (these use `Date.now()` directly, not
   `renderNow`):
   - the websocket append cutoff `Date.now() - MAX_RETAIN_MS` (`useMonitor.js:242-243`) →
     `serverNow() - MAX_RETAIN_MS`;
   - the `mergeLiveSeries` cutoff `Date.now() - MAX_RETAIN_MS` in `loadLive` (`:102`) → a server-time
     cutoff (the just-received `snapNowMs - MAX_RETAIN_MS`, or `serverNow() - MAX_RETAIN_MS`).
   Net result: the **viewer's absolute clock no longer decides** what is in-window or retained — only
   server time does, and the points (server-time `t`) and the window are then on the same clock.

### Part B — progressive load, first paint, no immutable re-fetch
4. **First paint = the visible window first.** On open, fetch the 60 s visible window and render it
   immediately; the first useful fetch must NOT be 600 s. (Today `MonitorPage.jsx:294`
   `setFetchWin(600)` forces the fetch/retention window to 600, so the first meaningful response is
   the 600 s one — change the orchestration so the visible 60 s paints first.)
5. **One-time background backfill.** After first paint (and independently of the websocket), fetch
   the rest of the retention **once** (`window=600`) in the background to fill the 10-min buffer,
   merged — never blocking first paint, and **not on a timer**. This preserves the race-repair intent
   of the current `:295-297` effect but makes it a single shot per open / job-load, not a standing
   full re-pull.
6. **Resync = recent tail only; never re-pull the full 600 s.** Change the steady-state resyncs to
   fetch a small recent tail instead of the full retained window. Affected call sites, all currently
   `loadLive()` with no override (so `window=600`):
   - the 30 s slow fallback (`useMonitor.js:183-185`);
   - the websocket reconnect catch-up (`:230-232`);
   - the `visibilitychange` catch-up (`:187-192`);
   - the `/ws/events` reconnect (`:210`) and the debounced machine refresh (`refreshSoon` → `:157-164`).
   Use a small constant window (e.g. `RESYNC_WINDOW_SEC ≈ 70` — enough to cover the 30 s fallback gap
   plus margin). Merge through `mergeLiveSeries` / `mergePoints` (dedup by `t`) so the overlap with
   the existing buffer is harmless, and history already held is never re-fetched.
   - Keep the full path (60 s paint + one 600 s backfill) ONLY for: initial open; a job
     create/update/delete or selection change (`:296` / `:304` / `:312`); and recovery from the
     503/no-backend reset (`:63-77`, where the buffer was emptied). A longer gap than the tail covers
     is acceptable to miss a few mid samples — the backfill / next full path repairs it; do not turn
     the tail back into a standing full pull.
7. **Do not fight the display-window selector.** `MonitorPage`'s own `win` state (`:289`, 60 vs 600)
   is the viewport window and stays as-is; the fetch/retention window (`fetchWin`) and the new resync
   tail are independent of it. Switching the display to 10 min must still show the already-retained
   10 min from the buffer **without** a full re-pull.

## Out of scope
- Any server / API / websocket-protocol change. The tail resync must use the existing `?window=`
  param (`internal/panel/monitor.go:68-72`); do NOT add a `since`/delta endpoint. If a server change
  seems truly required, **STOP and report** rather than editing the backend (it is not in `touches`).
- Agent-vs-server clock skew. This task anchors the view to the server's snapshot time; harmonising
  the agents' own clocks is a separate operational concern.
- The stuck-"running" command overlay (a server-side stale-session matter, discussed separately).
- History view / `useMonitorHistory`, the Grafana tab, the Probe-config tab.
- The agent Flusher / delivery backlog, and the websocket transport itself.
- Any visual restyle or new UI element — this is load/render timing + clock logic only. No CSS change
  is expected (so `app.css` should not need rebuilding; rebuild it only if you do change CSS).

## Done means
- A viewer whose machine clock is wrong (minutes off) still sees the live chart populate: the window
  and retention are anchored to server time, not the browser clock. (No headless harness — covered by
  the unit test on the server-now helper plus reasoning in `log.md`.)
- First paint shows the last 60 s quickly; older history fills in afterward in the background; there
  is **no** repeated full `window=600` fetch in steady state — resyncs fetch only a small recent tail.
- The websocket stays the primary live source; the 30 s fallback / reconnect / visibility / events
  resyncs only top up the recent tail (merge, dedup by `t`) and never wipe or fully re-pull the
  buffer.
- Pause, Return-to-live, the display-window switch (60 ↔ 600), the command/interval overlays
  (including T-0116 shot bars) and T-0113 scroll/pan, the 503/no-backend reset, and the `/ws/events`
  refresh all behave as before; T-0106 nulls pass through unchanged.
- The new server-now helper has a unit test in `web/src/lib/monitorChart.test.mjs`.
- `go build ./...` reproducible; `scripts/test.sh server` passes (bundle-embed); `web/assets/dist/app.js`
  rebuilt. No real data; frontend-only.

## Facts this brief relies on
- Fetch window pinned to 600: `web/src/pages/MonitorPage.jsx:269-270` (destructures useMonitor's
  `win`/`setWin` as `fetchWin`/`setFetchWin`), `:294` (`setFetchWin(600)` on mount), `:295-297`
  (the `fetchWin === 600 && liveSnapshot.windowSec < 600 → loadLive(600)` backfill effect).
- `loadLive` fetches `?window=${overrideWin ?? winRef.current}`: `web/src/hooks/useMonitor.js:58-60`;
  `win`/`winRef` default 60: `:18`, `:43`, `:48`; `MAX_RETAIN_MS = 600000`: `:6`.
- Snapshot captures server time but it is unused for the render clock: `useMonitor.js:103-104`
  (`snapNowMs: d.now ? new Date(d.now).getTime() : Date.now()`).
- `mergeLiveSeries` cutoff uses client clock: `useMonitor.js:102`
  (`Date.now() - MAX_RETAIN_MS`).
- Render clock is `Date.now()`: `MonitorPage.jsx:403-408` (`nowRef`, `renderNow`); it feeds
  `retainedExtent` (`:413`, cutoff `renderNow - 600000`), `liveViewport` (`:414`), the window filter
  and retention trim in the `liveView` memo (`:456` `now = renderNow`, `:459-460` `from`/`to`/
  `retainCutoff`, `:468` trim, `:470-471` in-window filter + drop-empty), and `hasSeries`/the
  "Waiting for results" empty state (`:673`, `:1557-1562`).
- Resync call sites, all `loadLive()` → `window=600`: 30 s fallback `useMonitor.js:183-185`; WS
  reconnect `:230-232`; `visibilitychange` `:187-192`; `/ws/events` reconnect `:210` and machine
  `refreshSoon` `:157-164`, `:206`; togglePause resume `:281`; job create/update/delete `:296`,
  `:304`, `:312`; initial effect `:168-170`.
- WS append path: `useMonitor.js:234-261` (cutoff `Date.now() - MAX_RETAIN_MS` at `:242-243`,
  `mergePoints` at `:258`, `dirtyRef` at `:260`).
- 503 / no-backend reset (keep): `useMonitor.js:63-77`.
- Pure helpers in the chart lib: `liveViewport({ now, earliest, windowSec, following, viewMax })`
  `web/src/lib/monitorChart.js:438-443`; `retainedExtent(map, activeKey, cutoff)` `:423-435`;
  `freezeLiveView(map, snapshot, now)` `:462-468` (filters `p.t >= now - 600000`);
  `mergePoints(existing, incoming, cutoffMs)` `:475-480`; `mergeLiveSeries(existingMap,
  incomingSeries, cutoffMs)` `:487`. Existing unit test file: `web/src/lib/monitorChart.test.mjs`.
- Server handler: `internal/panel/monitor.go:68-72` (`windowFrom` — only `?window=`, clamp
  `[10, 600]`, default 60), `:64-65` (`defaultWindowSec=60`, `maxWindowSec=600`), `:176-177`
  (`now := time.Now()`, series filtered to `[now-win, now]` by server time), `:260` (response
  carries `"now"`, `"window_sec"`, `"series"`). There is no `since`/delta parameter.
- The single coalesced 1 s render driver + visibility gating (keep; from T-0112):
  `useMonitor.js:176-181` (tick), `:187-192` (visibility one-shot).
- T-0106 unknown-preservation (do not coerce to 0): `useMonitor.js:118-123`.

## Notes for the doer
- Read `AGENTS.md` and `workflow/rules/enforced.md` first. Frontend-only; stay within `touches`
  (new test files are free). **Stop on hook refusal; if a fact doesn't match the code, STOP and
  report** rather than working around it.
- **Implement directly — NOT two-phase.** This is a data-flow / timing / clock-logic change with no
  new visual element, like T-0112; no sample is needed.
- **Do not change what `MonitorPage` consumes from `useMonitor`** (`seriesMapRef`, `renderTick`,
  `liveSnapshot`, `loadLive`, `win`/`setWin`). If a change would alter that contract, STOP and report.
- **Keep the T-0112 model:** one throttled 1 s render driver, visibility-gated; the websocket is the
  primary live source. Do NOT reintroduce a steady-state full poll — the whole point is to stop the
  repeated full `window=600` pulls.
- Keep the T-0106 contract: never coerce `packets` / `interval_packets` nulls to 0.
- No headless / check-app harness exists; the guard is the Go server bundle-embed test + the esbuild
  build + the `monitorChart.test.mjs` unit test (run it: `node --test web/src/lib/monitorChart.test.mjs`).
  Rebuild `web/assets/dist/app.js` (only rebuild `app.css` if you actually change CSS — not expected).
- Append a `log.md` entry ending in the `wf:` footer; commit inside `touches`. Supervisor owns review,
  state, and the whole-suite trial merge.
