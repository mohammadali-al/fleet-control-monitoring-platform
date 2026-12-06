---
id: T-0114
title: monitor-scrollbar-align-top
state: merged            # draft | ready | running | blocked | review | changes | merged | closed
touches: [web/src/pages/MonitorPage.jsx, web/assets/css/components.css, web/assets/dist/app.js, web/assets/dist/app.css]
tests: [server]
after: []
shares: {}
model: {claude: "sonnet high"}
operator_check: "In Monitor > Live view, when you scroll back from live the faint scroll indicator now sits pinned to the TOP edge of the plot area instead of near the bottom, so it no longer overlaps the response-time lines/data. Everything else about it (only visible when detached, track = retained extent, thumb = visible window, pointer-transparent) is unchanged."
---

## Why
The live-chart scroll indicator added in T-0113 is positioned near the **bottom** of the plot area,
where it overlaps the response-time lines and the data markers (see operator screenshot). The operator
wants it pinned to the **top** edge of the plot instead, clear of the data.

## What to build
**Frontend only. No logic change** — this is purely the vertical placement of the existing
`.mchart-scroll` indicator. All other behavior (visible only when `!viewport.following`, track =
retained extent, thumb = `[xMin, xMax]`, `pointer-events:none`, `aria-hidden`) stays exactly as is.

1. **JSX** (`web/src/pages/MonitorPage.jsx`): in the scroll-indicator overlay's inline `style`
   (`:1548-1549`), replace the `bottom` offset (currently `bottom: ${host.clientHeight - area.bottom}px`)
   with a **top** offset aligned to the plot's top edge: `top: ${area.top}px`. Keep `left`/`right`
   as they are. Keep the `area && host` guard and the CSS fallback for when `area` is not ready yet.
2. **CSS** (`web/assets/css/components.css:607`): change the `.mchart-scroll` fallback rule from
   `bottom: 26px` to a small top offset near the plot top (e.g. `top: 8px`) so the fallback (used
   before `area()` is available) also sits at the top. Leave everything else on the rule unchanged
   (`left`, `right`, `height`, `z-index`, `border-radius`, `pointer-events`, `background`), and leave
   `.mchart-scroll__thumb` (`:608`) unchanged.
3. Rebuild the bundles `web/assets/dist/app.js` and `app.css` via the repo web build path
   (`cd web && node build.mjs`).

## Out of scope
- Any change to scroll/pan behavior, the wheel handler, `wheelPanPixels`, visibility rule, or the
  thumb's horizontal position math.
- The data-flow hook (`useMonitor.js`), `MonitorChart.jsx`, History view, or any other page.
- Restyling the indicator (colors/height/opacity) or making it draggable.

## Done means
- When detached from live, the scroll indicator renders at the **top** edge of the plot area, not
  overlapping the lines; its horizontal extent/thumb and all other behavior are unchanged.
- The CSS fallback also positions it at the top (verify by reasoning about the `area`-not-ready case).
- `go build ./...` reproducible; `scripts/test.sh server` passes (bundle-embed); `app.js` + `app.css`
  rebuilt. No real data; frontend-only.

## Facts this brief relies on
- Scroll indicator overlay + its inline style (change `bottom` → `top`):
  `web/src/pages/MonitorPage.jsx:1548-1549` (`const style = area && host ? { left: ..., right: ...,
  bottom: \`${Math.max(0, host.clientHeight - area.bottom)}px\` } : undefined`), rendered at `:1552`
  (`<div className="mchart-scroll" id="mon-scroll" aria-hidden="true" style={style}>`), plot host ref
  `livePlotRef` at `:265`/`:1516`, chart area via `liveChartRef.current.area()` (`:1546`).
- CSS fallback rule (change `bottom: 26px` → top offset): `web/assets/css/components.css:607`
  (`.mchart-scroll { ... bottom: 26px; ... }`); thumb rule `:608` (unchanged).

## Notes for the doer
- Read AGENTS.md and `workflow/rules/enforced.md` first. Frontend-only; stay within `touches`
  (new test files are free). Stop on hook refusal; if a fact doesn't match the code, STOP and report.
- **Implement directly — not two-phase.** This is a one-property placement tweak (bottom → top) in
  the JSX inline style plus the matching CSS fallback; no new design/sample.
- No headless/check-app harness exists; guard is the Go bundle-embed test + the esbuild build.
  Rebuild both bundles. Append a `log.md` entry ending in the `wf:` footer; commit inside `touches`.
