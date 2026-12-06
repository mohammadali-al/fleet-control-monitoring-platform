## Doer entry (Phase 1 only)
Created `workflow/design/samples/T-0113-live-chart-scroll.html` from the real Monitor live-tab markup and
real stylesheets, showing (a) following live with no scrollbar and (b) detached with the proposed thin faint
`.mchart-scroll` bar plus the existing "Live" return control. Only new UI is the commented inline `<style>`.
`review-1.md` records placement, visibility rule (`!viewport.following`), track/thumb mapping, class names, and
the recommendation (indicator-only). No edits to `web/src/**`, CSS or bundles; no tests run (no code change).
STOPPED for supervisor sample approval before Phase 2.

<!-- wf: commits=pending left=- tests=none:n/a blocked=no -->

## Doer entry (Phase 1 revision)
Sample reworked into one interactive chart (wheel/drag pans a simulated 10 min dataset; `.mchart-scroll` and the
Live button appear only when detached). Removed the `.mchart-note` nav hint from the sample. `review-1.md`
updated: Phase 2 must remove that paragraph entirely. Still Phase 1 only; no web/src, CSS or bundle edits.

<!-- wf: commits=73df244,184a0e7,0578095 left=- tests=none:n/a blocked=no -->

## Doer entry (Phase 2)
Implemented to match the approved sample. `wheelPanPixels`: `deltaX || deltaY` (deltaMode scaling kept; up = back in
time, via existing `queue` sign). MonitorPage: indicator-only `.mchart-scroll` + thumb inside `#mon-plot`, rendered
only when `!viewport.following`; track = `extent.earliest`..`renderNow`, thumb = `[liveBounds.xMin, xMax]` as
left/width %; positioned from `liveChartRef.area()` (CSS fallback 76/10/26px), `pointer-events:none`. Nav-hint
`.mchart-note` paragraph removed entirely and the `navigationDescription="mon-navigation"` prop dropped (no dangling
aria-describedby; MonitorChart.jsx untouched). CSS added to `components.css`; both bundles rebuilt
(`cd web && node build.mjs`). Unit test extended (9 pass). `scripts/build.sh` and `scripts/test.sh server` pass.
No headless/check-app harness exists, so no visual check. useMonitor.js and T-0112 helpers untouched.

<!-- wf: commits=73df244,184a0e7,0578095 left=web/node_modules tests=server:pass blocked=no -->
