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

<!-- wf: commits=see-git-log left=- tests=none:n/a blocked=no -->
