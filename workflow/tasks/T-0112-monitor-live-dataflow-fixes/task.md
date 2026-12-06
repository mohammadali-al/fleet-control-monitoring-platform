---
id: T-0112
title: monitor-live-dataflow-fixes
state: merged            # draft | ready | running | blocked | review | changes | merged | closed
touches: [web/src/hooks/useMonitor.js, web/src/lib/monitorChart.js, web/assets/dist/app.js]
tests: [server]
after: []
shares: {}
model: {claude: "sonnet high"}
operator_check: "Monitor > Live view no longer flickers or snaps back every few seconds: the chart updates smoothly from the websocket stream; the 5 s full-replace poll is gone (reconnect / tab-visible / slow-fallback resync MERGE into the buffer instead of wiping the 10-min history); a backgrounded tab does not burst on refocus; and samples render in time order with no empty gap between old data and the newest point. Window switch (60 s / 10 min), Pause, and the 'no backend' state behave exactly as before."
---

## Why
The Monitor live view has a data-flow design flaw: the 5 s snapshot poll and the websocket
stream fight over the same buffer. `loadLive()` does a full **replace** of `seriesMapRef.current`
with only the server's window (60 s), while the websocket handler **appends** to that same map up
to 10 min. Every 5 s the poll wipes the 10-min buffer back to 60 s and the websocket regrows it —
the visible flicker / "rapid refresh" / snap-back. There is no dedup or merge (points can appear in
both the snapshot and a websocket batch), three uncoordinated triggers re-render growing arrays, and
the websocket render path ignores `document.hidden` so a backgrounded tab accumulates renders and
bursts on refocus. Points are also pushed in arrival order without sorting or continuous trimming, so
out-of-order/gappy arrivals can render newest-first with an empty middle. This task fixes the
client-side flow; it is not a transport change.

## What to build

**Frontend only. No backend, no API, no websocket-protocol change.** All changes are in the hook
plus one extracted pure helper. (The chart UX — wheel scroll + scrollbar — is a separate task,
T-0113. Do not touch the chart components here.)

1. **Merge, don't replace (kills the poll↔ws fight).** Change `loadLive` so the server snapshot is
   **merged into** the existing `seriesMapRef.current` instead of overwriting it
   (`web/src/hooks/useMonitor.js:102`). Per series key: union the snapshot's points with the points
   already in the buffer (including websocket-appended points newer than the snapshot), **dedup by
   timestamp `t`**, keep sorted by `t`, and trim to the 10-min cutoff. Extract the merge into a
   **pure, unit-testable helper** in `web/src/lib/monitorChart.js` (e.g.
   `mergeLiveSeries(existingMap, incomingSeries, cutoffMs)` returning the new map) and unit-test it.
   The 503 / no-backend branch (`web/src/hooks/useMonitor.js:63-77`) still resets to empty — keep that.
2. **Remove the 5 s full re-poll as the steady-state driver** (`web/src/hooks/useMonitor.js:173-177`). The
   websocket stream is the primary live source. Keep resync **only** as a safety net, all via the
   merge path (never replace): (a) on websocket reconnect (already fires at `:227`), (b) when the tab
   becomes visible again (`visibilitychange` → one merge), and (c) a slow fallback (≈ 30 s) in case
   the socket silently stalls. None of these may wipe the buffer.
3. **One coalesced render scheduler.** Collapse the three current triggers — the 1 s `tickIv`
   (`:178-182`), the 250 ms websocket `scheduleRender` (`:210-217`), and `loadLive`'s `setRenderTick`
   (`:135`) — into a single throttled render driver. While **following live** the time axis must keep
   advancing, so keep a ~1 s cadence for that; a websocket batch should mark "dirty" and be picked up
   by the same throttled tick rather than firing its own render. No double-fire.
4. **Consistent visibility gating.** The websocket append path currently renders regardless of
   `document.hidden` (`:210-217`), while the poll/tick skip when hidden (`:174`, `:179`). Make the
   render scheduler uniformly respect `!paused && !document.hidden`. Appending incoming points to the
   buffer while hidden is fine; just do not schedule renders while hidden, and do exactly one render
   when the tab becomes visible.
5. **Ordered, gap-safe buffer.** On every websocket batch, keep each series' `points` **sorted by `t`
   and trimmed by cutoff every time** — not only when `length > 500` (`:254-257`, `:255`) — and dedup
   against existing `t` so a snapshot/ws overlap cannot double-add. Result: older samples first,
   continuous, newest appended at the right edge; never newest-with-empty-middle.

Everything else stays identical: window switching 60↔600 (`loadLive(600)` path), Pause/freeze
(`freezeLiveView`), the `/ws/events` machine online/offline refresh (`refreshSoon`), command/interval
overlays, and the **T-0106 unknown-preservation contract** (never coerce `packets` / `interval_packets`
nulls to 0).

## Out of scope
- Any server / agent / websocket-protocol change, or investigating agent-flusher / delivery backlog
  (separate concern; noted in the design file, not this task).
- The chart interaction UX — mouse-wheel horizontal scroll and the scrollbar affordance — that is
  **T-0113**. Do not edit `MonitorChart.jsx` or the chart geometry/pan helpers here (except the new
  `mergeLiveSeries` data helper in `monitorChart.js`).
- History view / `useMonitorHistory`, Grafana tab, config tab.
- Changing the unknown/legacy packet handling, adding new chart types, or any restyle.

## Done means
- Live view updates smoothly from the websocket with **no 5 s snap-back / flicker**; the 10-min
  buffer is never wiped by a resync (resyncs merge).
- Switching a backgrounded tab back to foreground does **not** produce a render burst.
- Samples always render in time order with no empty middle; snapshot/ws overlap never duplicates a
  point.
- Window switch, Pause, `/ws/events` refresh, 503/no-backend, and overlays behave exactly as before;
  T-0106 nulls still pass through unchanged.
- `mergeLiveSeries` has a unit test (`web/src/lib/monitorChart.test.mjs`) covering dedup-by-`t`,
  keep-tail (ws points newer than snapshot survive), sort order, and cutoff trim.
- `go build ./...` reproducible; `scripts/test.sh server` passes; `web/assets/dist/app.js` rebuilt
  (bundle-embed server test still passes). No real data; frontend-only.

## Facts this brief relies on
- Full-replace of the buffer on every load: `web/src/hooks/useMonitor.js:102`
  (`seriesMapRef.current = nextSeries`).
- `loadLive` also bumps a render: `web/src/hooks/useMonitor.js:135` (`setRenderTick`).
- The 5 s poll + 1 s tick, both gated on `document.hidden`: `web/src/hooks/useMonitor.js:173-182`
  (`pollIv` `:173-177`, `tickIv` `:178-182`; hidden checks `:174`, `:179`).
- Websocket render path NOT gated on `document.hidden`: `web/src/hooks/useMonitor.js:210-217`
  (`scheduleRender`).
- Websocket append + length-based trim: `web/src/hooks/useMonitor.js:254-257` (push, `:255`
  `if (s.points.length > 500)`), cutoff at `:239`.
- Reconnect resync already calls `loadLive`: `web/src/hooks/useMonitor.js:226-228`.
- 503 / no-backend reset branch: `web/src/hooks/useMonitor.js:63-77`.
- Pause/freeze helper (keep): `web/src/lib/monitorChart.js:461` (`freezeLiveView`); retained-window
  cutoff is 10 min (`MAX_RETAIN_MS = 600000`, `web/src/hooks/useMonitor.js:5`).
- T-0106 unknown-preservation (do not coerce to 0): `web/src/hooks/useMonitor.js:118-123`.

## Notes for the doer
- Read AGENTS.md and `workflow/rules/enforced.md` first. Frontend-only; stay within `touches` (new
  test files are free). Stop on hook refusal; if a fact doesn't match the code, STOP and report.
- **No visual design here — implement directly (not two-phase).** This is a data-flow/logic change in
  the hook plus one pure helper. The consumer (`MonitorPage.jsx`) reads `seriesMapRef`, `renderTick`,
  and `liveSnapshot` the same way — do not change that contract; if a change would alter what
  `MonitorPage` consumes, STOP and report instead.
- There is no headless-browser harness in this repo; the guard is the Go server bundle-embed test +
  the esbuild build + the `monitorChart.test.mjs` unit test (run it). Rebuild `web/assets/dist/app.js`.
- Keep the T-0106 contract: never coerce `packets` / `interval_packets` nulls to 0.
- Append a `log.md` entry ending in the `wf:` footer; commit inside `touches`. Supervisor owns review,
  state, and the whole-suite trial merge.
