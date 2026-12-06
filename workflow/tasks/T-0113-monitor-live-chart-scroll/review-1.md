# T-0113 review 1: Phase 1 sample (scrollbar proposal)

Sample: `workflow/design/samples/T-0113-live-chart-scroll.html`. It links the real stylesheets and reuses
the real Monitor live-tab markup (page head, tabs, controls row, KPI tiles, `.chart-ph` figure,
`.mchart-head`, `ChartLegend` markup, `#mon-plot` / `.mchart`, `.mchart-live-controls` + `.mchart-live`,
`.mchart-note`, `.ovl` overlay). The Chart.js canvas is stood in for by an SVG (synthetic data). The only
new UI is the `.mchart-scroll` element, isolated in a commented `<style>` block.

## Proposed DOM placement
A new sibling inside `#mon-plot` (`MonitorPage.jsx` ~1515), rendered after `<MonitorChart>`:
`<div class="mchart-scroll" aria-hidden="true"><div class="mchart-scroll__thumb" style="left:X%;width:Y%"></div></div>`.
It is absolutely positioned like `.mchart-live-controls`. Horizontal inset equals the chart plot rectangle
(`PLOT_INSET_L` = 76px left, `PLOT_INSET_R` = 10px right, or `liveChartRef.area()` left/right), and its
bottom edge sits on the plot-area bottom (`area().bottom`) so it overlays the x-axis line, not the labels.
`pointer-events: none`, so it never blocks the chart.

## Visibility rule
Render only when `!viewport.following` (detached). Not rendered while following live. Paused-but-following
shows no bar (position cannot change). "Return to live" (`.mchart-live`, already shown when
`!following || paused`) sets following and removes the bar.

## Track / thumb mapping
- Track = retained extent from `retainedExtent` (earliest ... now), full plot width.
- Thumb = visible window `[liveBounds.xMin, liveBounds.xMax]`:
  `left% = (xMin - earliest) / (now - earliest) * 100`, `width% = (xMax - xMin) / (now - earliest) * 100`,
  both clamped to 0..100. Thumb flush right means at live edge (cannot occur while detached except at the boundary).

## CSS class names
`.mchart-scroll` (track) and `.mchart-scroll__thumb`, in `components.css`, using existing tokens:
track `color-mix(in srgb, var(--text) 6%, transparent)`, thumb `... 32% ...`, height 6px, radius 3px.
Faint by design, no hover/focus states since it is indicator-only.

## Recommendation: indicator-only
Ship as an indicator, not drag-interactive. Reasons: the brief's must-have is the position affordance;
pan already has drag, wheel, Shift+scroll and keyboard; an interactive thumb would need pointer
capture and 6px hit-target and conflict with the canvas drag at the same edge, and keeps
`pointer-events: none` guaranteeing no regression. Drag-to-pan can be a follow-up (it would reuse
`panLive` -> `panLiveViewport`).

## Also in Phase 2
Hint text becomes e.g. "Drag horizontally, use the mouse wheel or Shift+scroll to pan." Mouse wheel
change in `wheelPanPixels` has no visual in the sample.

## Revision 1 (operator feedback)
- (a) The sample now demonstrates ONE interactive, scrollable chart instead of two static states. A small
  vanilla script simulates a 10 min retained synthetic dataset and a 5 min visible window. Mouse wheel
  (deltaX if present, else deltaY) or drag over the chart pans; moving off the live edge shows `.mchart-scroll`
  (thumb left/width computed from the extent) and the "Live" button; scrolling forward to the live edge or
  clicking "Live" hides both. Data keeps arriving while detached (the thumb drifts left), as in the real model.
- (b) Phase 2 must REMOVE the navigation-hint paragraph (`<p className="mchart-note" id="mon-navigation">`,
  "Drag horizontally, scroll horizontally or Shift+scroll to pan. ...") from `MonitorPage.jsx` entirely, not
  reword it. This supersedes the "Also in Phase 2" hint-rewrite note above and brief item 4. Because the chart's
  `navigationDescription="mon-navigation"` / `aria-describedby` points at that id, Phase 2 must also drop (or
  repoint) that prop so no dangling reference remains. The sample omits the paragraph.
