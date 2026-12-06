---
id: T-0116
title: monitor-overlay-group-by-shot
state: merged            # draft | ready | running | blocked | review | changes | merged | closed
touches: [web/src/hooks/useMonitor.js, web/src/pages/MonitorPage.jsx, web/assets/css/components.css, web/assets/dist/app.js, web/assets/dist/app.css]
tests: [server]
after: [T-0115]
shares: {}
model: {claude: "sonnet high"}
operator_check: "In Monitor, a single command shot that ran on several machines now shows as ONE overlay bar (spanning from the earliest start to the latest end) instead of one split bar per machine. Hovering it shows a per-machine breakdown: each machine's command, when it ended / terminated (or 'running'), its duration/status, and packets. Faint tick marks on the bar still mark where each machine finished. A shot on one machine looks as before; commands with no shot id (legacy/shell) fall back to the current one-bar-per-session behavior."
---

## Why
A single command shot across several machines currently renders as **one overlay bar per machine**,
each ending at that machine's own finish time (`web/src/pages/MonitorPage.jsx:597`, `cmds.map` → one marker per
session, `left`/`width` from `startMs`/`endMs`). The operator wants **one bar per shot**, with the
per-machine detail (command, end/termination time, status) available on hover. T-0115 adds the
`shot` id on each `commands[]` entry; this task groups the overlay by it.

## What to build
**Frontend only.** Group the live command overlay by `commands[].shot` (added by T-0115). No backend,
no API change.

### Phase 1 — sample first (STOP for approval)
Build a sample `workflow/design/samples/T-0116-overlay-group-by-shot.html` from the REAL Monitor
live-chart markup + stylesheets (same approach as `T-0113-live-chart-scroll.html`), showing the
grouped overlay:
- one bar per shot spanning earliest-start → latest-end;
- a distinct tone for the "still running" portion when any machine in the shot is still running;
- faint per-machine **end-ticks** on the bar where each machine finished;
- the hover tooltip with the per-machine breakdown (command once if identical / per-machine if they
  differ; each machine: end or termination time, duration, status running/finished, packets), capped
  at ~5 machines + "+N more".
Record the proposed grouping + tooltip layout in `review-1.md`, then **STOP and hand back for
supervisor/operator approval**. Do not edit `MonitorPage.jsx` / CSS / bundles until approved.

### Phase 2 — implement (after approval)
0. **Pass `shot` through to the page** (`web/src/hooks/useMonitor.js`): the `setLiveSnapshot` commands
   map (~`:110-124`) currently copies only `session/machine/command/user/mode/startMs/endMs/packets/
   interval_packets` and drops `shot`. Add `shot: c.shot || ''` so `displaySnapshot.commands` (and
   thus `cmds` in MonitorPage) carries the backend id (T-0115 sends it as `commands[].shot`). Without
   this every bar falls back to per-session. Keep the T-0106 null pass-through unchanged.
1. **Group `cmds` by `shot`** before building overlay markers (`web/src/pages/MonitorPage.jsx:596-647`). For each
   shot group build ONE marker: `left` from the earliest `startMs`, `width` to the latest
   `endMs || now`; "running" if any member has no `endMs`. **Fallback:** entries with an empty
   `shot` are each their own group (current one-per-session behavior) — never merge empty-shot
   commands together.
2. **Per-machine tooltip.** The grouped marker's `tipLines` list each machine: its command (shown
   once if all identical, else per machine), end/termination time (or "running"), duration, status,
   and packets (reuse the existing `c.packets` / `c.interval_packets` handling and the T-0106
   unknown-preservation — never coerce nulls to 0). Cap to ~5 machines + "+N more".
3. **End-ticks.** Render faint tick marks within the bar at each member machine's finish position
   (skip for still-running members). Keep them subtle; `pointer-events:none`.
4. **CSS** (`web/assets/css/components.css`) for the running-portion tone and the end-ticks, reusing
   existing tokens. Keep the `.ovl` row layout. Then rebuild bundles `web/assets/dist/app.js` + `app.css`.

## Out of scope
- The backend shot id (T-0115) and any API change.
- Maneuver orchestration / maneuver RunID (operator says it's not working — ignore).
- The History view, the chart-point tooltip's command list (leave as is — could align later), the
  Command Runner page, and the live scrollbar.
- Making the overlay bar draggable or any new interaction beyond the existing hover.

## Done means
- A shot on multiple machines renders as ONE overlay bar (earliest start → latest end), with faint
  per-machine end-ticks; hovering shows the per-machine breakdown (command, end/termination time,
  duration, status, packets), capped.
- A still-running shot shows a running-tone portion to "now"; a single-machine shot looks as before;
  empty-`shot` (legacy/shell) commands fall back to one bar per session and are never merged together.
- Sample approved before any component/CSS edit.
- `go build ./...` reproducible; `scripts/test.sh server` passes (bundle-embed); `app.js` + `app.css`
  rebuilt. No real data; frontend-only.

## Facts this brief relies on
- Overlay markers built per-session (change to per-shot): `web/src/pages/MonitorPage.jsx:597`
  (`const markers = cmds.map((c) => {`), `left`/`width` from `startMs`/`endMs` at `:599-601`, duration
  `:602`, tooltip `tipLines` `:610-645`, marker object `:645-650` (`session`, `leftPct`, `widthPct`,
  `tipLines`).
- Commands come from the snapshot with the new field: `commands[].shot` (T-0115), mapped into
  `displaySnapshot.commands` with `startMs`/`endMs`/`machine`/`command`/`packets`/`interval_packets`
  in the `setLiveSnapshot` map at `web/src/hooks/useMonitor.js:110-124` (this is where `shot` must be
  added — item 0); `cmds`/interval filter for the window at `web/src/pages/MonitorPage.jsx:517`.
- The `.ovl` overlay row container: `web/src/pages/MonitorPage.jsx:1558` (rendered after the chart).
- Existing sample format to mirror: `workflow/design/samples/T-0113-live-chart-scroll.html`.
- T-0106 unknown-preservation (do not coerce to 0): `web/src/pages/MonitorPage.jsx:118-123`.

## Notes for the doer
- Read AGENTS.md and `workflow/rules/enforced.md` first. Frontend-only; stay within `touches` (new
  sample/test/review files are free). Stop on hook refusal; if a fact doesn't match the code, STOP.
- **Two-phase: Phase 1 sample + `review-1.md`, then STOP for approval before Phase 2.**
- Depends on T-0115 (needs `commands[].shot`); base on current `main` after T-0115 is merged. If
  `shot` is missing/empty on the data, fall back gracefully (one bar per session) — do not break the
  overlay when the backend id is absent.
- SPA React chart only; if a legacy monitor overlay exists, report rather than inventing parity.
- No headless/check-app harness; guard is the Go bundle-embed test + esbuild build. Rebuild both
  bundles. Append a `log.md` entry ending in the `wf:` footer; commit inside `touches`.
