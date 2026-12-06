---
id: T-0113
title: monitor-live-chart-scroll
state: merged            # draft | ready | running | blocked | review | changes | merged | closed
touches: [web/src/components/MonitorChart.jsx, web/src/lib/monitorChart.js, web/src/pages/MonitorPage.jsx, web/assets/css/components.css, web/assets/dist/app.js, web/assets/dist/app.css]
tests: [server]
after: [T-0112]
shares: {}
model: {claude: "sonnet high"}
operator_check: "In Monitor > Live view, scrolling the mouse wheel while the pointer is over the chart pans the timeline horizontally (previously only trackpad horizontal-scroll or Shift+scroll did). While the view is following live (the window keeps moving) NO scrollbar is shown; once you scroll back in time (detached from live) a thin, faint/transparent horizontal scrollbar appears showing where you are within the retained 10-min window, and it disappears again when you return to live. Keyboard Left/Right and click-drag panning still work."
---

## Why
The live chart already supports click-drag panning and trackpad/Shift+scroll panning, but a plain
mouse wheel over the chart does nothing horizontal (`wheelPanPixels` only uses `deltaY` when Shift is
held). The operator wants the mouse wheel to scroll the timeline horizontally when the pointer is on
the focused chart. They also want a scroll-position affordance: while the view is following live (and
therefore moving) no scrollbar should clutter the chart, but once the operator scrolls back in time
(detached from live) a thin, faint/transparent horizontal scrollbar should appear to show that they
have scrolled and where they are in the retained 10-min window — disappearing again on return to live.

## What to build

**Frontend only. No backend, no API change.** The live viewport model already exists:
`viewport = { following, viewMax }` (`web/src/pages/MonitorPage.jsx:289`), `liveViewport` / `panLiveViewport`
(`web/src/lib/monitorChart.js:438`, `:446`), retained extent via `retainedExtent` (`:423`), and
pan is wired through `onPan={panLive}` (`web/src/pages/MonitorPage.jsx:1524`, `panLive` at `:445`). This task adds
a wheel mapping and a scrollbar overlay keyed off `following`; it must NOT change the live data flow
(that is T-0112) or the pan math semantics.

### Phase 1 — sample first (STOP for approval)
Create a UI sample (from existing Monitor markup/tokens) showing the scrollbar's two states:
(a) following live → no scrollbar; (b) detached → thin faint/transparent horizontal bar with a thumb
indicating position within the 10-min extent. Record the proposed DOM placement / interaction (and
whether the bar is drag-interactive or indicator-only) in `review-1.md`, then **STOP and hand back for
supervisor sample approval.** Do not edit `MonitorChart.jsx` / `MonitorPage.jsx` / CSS or rebuild the
bundles until approved.

### Phase 2 — implement (after approval)
1. **Mouse-wheel horizontal scroll.** Change `wheelPanPixels` (`web/src/lib/monitorChart.js:454`) so a
   plain vertical wheel (`deltaY`, no Shift, no `deltaX`) also pans horizontally. Precedence: use
   `deltaX` when present (trackpad horizontal); otherwise use `deltaY`. Keep the `deltaMode` unit
   handling. The wheel handler already `preventDefault`s only when it actually pans
   (`web/src/components/MonitorChart.jsx:145-152`), so page scrolling is suppressed just for a focused/hovered chart that
   is panning — keep that behavior. Add/extend a unit test for `wheelPanPixels` in
   `web/src/lib/monitorChart.test.mjs` (plain `deltaY` now yields horizontal pixels; `deltaX` still
   wins when present; `deltaMode` line/page scaling preserved).
2. **Scrollbar overlay.** Render a thin horizontal scrollbar inside the live plot container
   `#mon-plot` (`web/src/pages/MonitorPage.jsx:1515`), aligned to the chart's plot rectangle (`liveChartRef.area()`,
   exposed via the chart ref). The track spans the **retained extent** (earliest … now from
   `retainedExtent`), and the thumb represents the current visible window `[liveBounds.xMin,
   liveBounds.xMax]` (`web/src/pages/MonitorPage.jsx:413`). **Visibility: show ONLY when `!viewport.following`**
   (detached); hidden whenever following live. Keep it unobtrusive — thin, faint/transparent, and it
   must not block pointer events on the chart when hidden.
3. **(If clean in one pass) make the thumb draggable** to pan, reusing `panLive` → `panLiveViewport`
   (`web/src/pages/MonitorPage.jsx:445`). If drag-to-pan cannot be done cleanly without risk, ship the scrollbar as
   an **indicator only** and report that in the log — the indicator is the must-have.
4. **Update the navigation hint text** (`web/src/pages/MonitorPage.jsx:1549-1551`) so it reflects that the mouse
   wheel now scrolls the timeline horizontally.
5. **CSS** in `web/assets/css/components.css` for the scrollbar (new class, e.g. `.mchart-scroll` /
   `.mchart-scroll__thumb`), reusing existing color/spacing tokens; no restyle of the chart itself.
   Then **rebuild** `web/assets/dist/app.js` and `app.css`.

## Out of scope
- The live data-flow fixes (merge/poll/render) — that is **T-0112**. Do not change `useMonitor.js` or
  the `seriesMapRef` append/trim logic.
- A scrollbar on the **History** chart (live view only). No new zoom, brush, or timescale controls.
- Any backend / API / websocket change; command execution; Grafana/config tabs.
- Terminal/hacker-skin or broader chart restyle; changing drag or keyboard pan semantics.

## Done means
- Mouse wheel over the focused/hovered live chart pans the timeline horizontally; `deltaX` still wins
  when present; page scroll is suppressed only while the chart is actually panning.
- While following live, no scrollbar is shown; when detached, a thin faint/transparent horizontal
  scrollbar shows the current window's position within the retained 10-min extent; it disappears again
  after "Return to live".
- Click-drag pan, Shift+scroll, and keyboard Left/Right still work unchanged.
- `wheelPanPixels` unit test updated/passing; sample approved before any component/CSS edit.
- `go build ./...` reproducible; `scripts/test.sh server` passes (bundle-embed test); `app.js` and
  `app.css` rebuilt. No real data; frontend-only.

## Facts this brief relies on
- Wheel pan math (change this): `web/src/lib/monitorChart.js:454` (`wheelPanPixels`; line 455 uses
  `event.shiftKey && !event.deltaX ? event.deltaY : event.deltaX`).
- Wheel handler + `preventDefault`-on-pan: `web/src/components/MonitorChart.jsx:145-152`; listener
  registered `:165`; the chart ref exposes `area()` `:51`.
- Viewport model + follow flag: `web/src/pages/MonitorPage.jsx:289` (`viewport`), bounds
  `:413` (`liveViewport`), follow reset `:421-426`, pan handler `panLive` `:445` (`panLiveViewport`).
- Viewport/extent helpers: `web/src/lib/monitorChart.js:423` (`retainedExtent`), `:438`
  (`liveViewport`), `:446` (`panLiveViewport`).
- Live plot container + existing live controls: `web/src/pages/MonitorPage.jsx:1515` (`#mon-plot`),
  `:1516-1518` (`.mchart-live-controls`, the "Return to live" button shown when `!following || paused`),
  chart mounted `:1522-1525` (`onPan={panLive}`, `navigationDescription="mon-navigation"`).
- Navigation hint text to update: `web/src/pages/MonitorPage.jsx:1549-1551` ("Drag horizontally,
  scroll horizontally or Shift+scroll to pan…").
- Existing pure-function unit tests live in `web/src/lib/monitorChart.test.mjs`.

## Notes for the doer
- Read AGENTS.md and `workflow/rules/enforced.md` first. Stay within `touches` (new test files are
  free). Stop on hook refusal; if a fact doesn't match the code, STOP and report.
- **Two-phase: do Phase 1 (sample + `review-1.md`) and STOP for supervisor approval before Phase 2.**
- **SPA (React) live chart only.** If a legacy monitor live chart with its own pan exists, report it
  rather than inventing parity there.
- Depends on T-0112 (shares `web/src/lib/monitorChart.js`); base on current `main` after T-0112 is
  merged. Do not reintroduce or alter the T-0112 merge logic.
- No headless-browser harness; guard is the Go bundle-embed test + esbuild build + the
  `monitorChart.test.mjs` unit test. Rebuild both bundles. If you change strings a bundle test
  asserts, update the test and say which.
- Append a `log.md` entry ending in the `wf:` footer; commit inside `touches`. Supervisor owns sample
  review, state, and the trial merge.
