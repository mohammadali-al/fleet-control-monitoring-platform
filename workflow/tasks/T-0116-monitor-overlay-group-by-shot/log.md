# T-0116 log

## Phase 1 - sample + review-1 (claude)
Built `workflow/design/samples/T-0116-overlay-group-by-shot.html` from the real Monitor live-chart markup and stylesheets
(mirrors T-0113's sample). It shows one overlay bar per shot (earliest start to latest end), a hatched running tail,
faint per-machine end-ticks, an empty-shot legacy bar kept separate, a one-machine shot unchanged, and the hover
tooltip with per-machine breakdown capped at 5 + "+N more" (plus static copies of three variants). New CSS lives only
in the sample's proposed block. Verified rendering with headless Chrome. Wrote `review-1.md`. Brief facts checked
against `MonitorPage.jsx:596-650` and `.ovl__mark` CSS; they match. Phase 2 not started; no `web/src` or CSS or bundle edits.
STOP for sample approval.

<!-- wf: commits=1accb6a left=- tests=none blocked=no -->

## Phase 1, revision 2 (claude)
Coordinator revisions. Replaced the single sample with two: `workflow/design/samples/T-0116-overlap-lanes.html` and
`workflow/design/samples/T-0116-overlap-ontop.html` (old `T-0116-overlay-group-by-shot.html` removed; it was my own file from
this task). Both now have an overlap scenario (shot s-7f3b starts and ends inside still-running s-7f3a) and a reachable
tooltip: hoverable with hide delay and hover bridge, `+N more` expands a scrollable list of all machines, Enter/ArrowDown moves
focus in, Esc closes. Rendered both in headless Chrome and checked the screenshots; the hover interaction itself was not
driven by a browser harness (none available), only syntax-checked. `review-1.md` updated with both variants, the tooltip
behaviour and a recommendation (lanes). Still Phase 1: no `web/src`, CSS or bundle edits. STOP for approval.

<!-- wf: commits=fdf8d38 left=- tests=none blocked=no -->

## Phase 1, revision 3 (claude)
Operator chose lanes. Removed the on-top sample; `workflow/design/samples/T-0116-overlap-lanes.html` is the approved design. Changes:
slimmer bars (0.8rem), Commands height 1 lane by default / 2 lanes when overlapping / capped at 2 lanes with the whole section scrolling
beyond that (thin always-visible scrollbar, bottom fade, "N more lanes" chip), and the tooltip glued to its bar (recomputed from the bar's
live rect on window and section scroll, hidden when the bar leaves view). Added a scenario switcher to the sample. Checked via headless Chrome
screenshots plus a scripted interaction run; `review-1.md` updated. Still Phase 1: no `web/src`, CSS or bundle edits. STOP for approval.

<!-- wf: commits=9a7b42a left=- tests=none blocked=no -->

## Phase 2 - implementation (claude)
Brief fact mismatch found and fixed by the supervisor (cf565bc): the commands mapping is in `web/src/hooks/useMonitor.js`, not MonitorPage.jsx, and dropped `shot`.
Item 0: `useMonitor.js` now passes `shot: c.shot || ''`; T-0106 null pass-through untouched.
`MonitorPage.jsx`: new `buildOverlayMarkers` groups by shot (empty shot = own bar per session, never merged), one bar per shot
(earliest start to latest end or now), running tail, end-ticks (not for single-machine shots), greedy lane assignment. New
`CommandOverlay` component: `.ovl` > `.ovl__scroll` > `.ovl__lanes`, 1 lane default / 2 lanes / cap at 2 and scroll with scrollbar,
fade and "N more lanes" chip. Hoverable tooltip used only by overlay bars (hide delay + bridge, "+N more" expands a scrollable list,
repositioned from the bar's rect on window and section scroll and resize, closed when the bar leaves view; focus opens, Enter/ArrowDown
enters the list, Esc closes). Shared `HoverTip` unchanged. Packets: null shows "packets n/a", never 0. `components.css` updated; bundles
rebuilt (`cd web && npm ci && node build.mjs`). `scripts/build.sh` ok, `scripts/test.sh server` pass, `node --test web/src/lib/monitorChart.test.mjs` 9 pass.
No headless/check-app harness exists, so the UI was not exercised in a browser; behavior mirrors the approved lanes sample, which was.

<!-- wf: commits=47d7e6e left=web/node_modules tests=server:pass blocked=no -->
