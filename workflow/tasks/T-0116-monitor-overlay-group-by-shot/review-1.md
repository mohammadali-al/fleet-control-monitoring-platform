# T-0116 review-1 (Phase 1: sample for approval)

Approved design sample (lanes, chosen by the operator): `workflow/design/samples/T-0116-overlap-lanes.html`. Real Monitor markup and
stylesheets, synthetic data, no network. The on-top variant was dropped.

Open either in a browser; hover or focus the bars in the Commands row. Below the chart are static copies of
four tooltip states (collapsed, expanded, differing commands, single machine). The sample includes an overlap
scenario: shot s-7f3a (`ls` on 9 machines, one still running) is still running when shot s-7f3b (`ping`, 3 machines)
starts and ends inside it, and shot s-7f3e (`df -h`) starts after s-7f3b ended but still overlaps s-7f3a. The grouping and tooltip
code in the sample's script is what Phase 2 ports into `MonitorPage.jsx:596-647`.

## Grouping
- Group `cmds` by `commands[].shot` (added by T-0115). One group, one marker, one `.ovl__mark`.
- An entry with an empty or missing `shot` is its own group (one bar per session, as today). Empty-shot
  entries are never merged with each other, even on the same machine or at the same time. Shown in the
  sample by the legacy `sh -c "tcpdump ..."` bar.
- Group order is order of first appearance in `cmds`, so bars keep the current left-to-right feel.
- A one-machine shot looks as before: no ticks, no running tail, and the existing three-line tooltip.

## Bar geometry
- `left` = earliest `startMs` among members, clamped to the window start. Right edge = latest `endMs`
  among members, or `now` if any member has no `endMs`; clamped to the window end.
  `width` = max(0.8%, span), capped at `100 - left`. Same formulas and clamps as today's per-session code.
- Running tone: when any member is still running, a hatched `.ovl__run` child covers the bar from the
  latest finished end to the right edge. If nobody has finished yet it covers the whole bar. The bar is
  otherwise the existing `.ovl__mark` look (border `--series-2`, fill `--accent-soft`). Hatch is
  `--series-2` at 38% so it works in both themes.

## End-ticks
- One `.ovl__tick` per finished member: 2px wide, `--series-2` at 60%, inset 18% top and bottom,
  `pointer-events:none`, positioned at `left:%` relative to the bar (end time mapped across min-start to
  max-end of the bar).
- Skipped for still-running members. Skipped entirely for a one-machine finished shot, where the bar
  end already is the tick. Ticks may coincide; that is fine.
- `.ovl__mark` gets `overflow:hidden` so children stay inside the border.

## Tooltip layout
Uses the existing `.tip` with the existing first-line-bold rendering; no new tooltip component. The grouped tip
adds `.tip--shot` (max-width 38rem instead of 20rem, because each machine line is long).
1. Bold line: the command if identical on every machine (clipped to 60 chars, as today), else
   `N machines, M commands`.
2. Summary: `N machines · <earliest start> to <latest end | now> · <K running | all finished>`.
3. Machine lines (first 5 shown collapsed; all reachable, see Reachable tooltip). Order: running first, then latest end first, so the machines still doing
   something are never hidden by the cap.
   - Same command: `wrk-05 · ended HH:MM:SS · 67 s · finished · 1,963 packets`
   - Running: `wrk-06 · running · 118 s · running · 3,340 packets`
   - Different commands: the command (clipped to 30 chars) follows the machine name.
   - Unknown packets stay unknown: `packets n/a`, never 0 (T-0106 rule). Phase 2 reuses `c.packets` and the
     `interval_packets` handling; per-interval text is not repeated per machine in the grouped tip.
4. A `+N more` button when the shot has more than 5 machines.
- A one-machine shot keeps today's lines: command, `machine · N s (running)`, packets line.

## Reachable tooltip (both variants)
Problem fixed: the old tip was `pointer-events:none` and vanished on mouseleave, so "+N more" could not be reached.
- `.tip--shot` is `pointer-events:auto`. A hide delay (about 220 ms) is cancelled when the pointer enters the tip,
  and a 16px invisible `::after` bridge covers the gap between bar and tip, so the pointer can travel bar to tip.
- The tip stays open while the pointer or focus is inside it; it closes after leaving both bar and tip.
- Collapsed: first 5 machines plus a `+N more` button. Hovering, focusing or clicking it expands the list in place to
  a scrollable container (`max-height: 11rem; overflow-y: auto`), so every machine is reachable by wheel or keys.
  The status word stays in every line (operator confirmed).
- Keyboard: focusing a bar opens its tip; Enter or ArrowDown on the bar moves focus into the tip (the scrollable list
  is `tabindex=0`, so arrow keys scroll it); Esc closes the tip and returns focus to the bar. Bars with a machine list
  carry `aria-describedby` pointing at the tip.
- Single-machine shots have no list and keep the three-line tip.
- Phase 2 caveat: the product's tip is one shared `<Tip>` (`MonitorPage.jsx:226-255`, `showTipFromEvent`/`hideTip`) that
  clears on `mouseleave`. Phase 2 needs a hoverable variant of that component (delay + bridge + Esc) used only by the overlay
  bars; the chart-point tooltip keeps its current behaviour.

## Overlapping shots: LANES chosen (revision 3)
The operator chose the lanes variant; the on-top sample is removed. The approved sample is
`workflow/design/samples/T-0116-overlap-lanes.html` (the old `T-0116-overlay-group-by-shot.html` and the on-top sample are gone).
It has a scenario switcher (No overlap, 2 overlapping, More than 2 lanes) so each height state can be seen.

- Lane assignment: greedy first fit by start time; a bar goes in the first lane whose previous bar ended before it starts.
  "Overlap" means two separate shots whose time ranges overlap. Nothing is occluded: every end-tick and running tail is visible.
- Thinner bars: bar height 0.8rem (was 1.2rem), lane pitch 1.2rem, 0.2rem padding top and bottom.
- Commands section height rule (CSS vars `--lanes` = lanes needed, `--vis` = min(lanes, 2)):
  - 1 lane (default, no overlap): 1.6rem tall (was 2rem).
  - 2 lanes (two shots overlap): 2.8rem.
  - More than 2 lanes: capped at 2 lanes tall (2.8rem) and the whole Commands section scrolls vertically.
- Structure: `.ovl` (label, fixed height) > `.ovl__scroll` (absolute inset 0, the scroller) > `.ovl__lanes` (height = lanes * 1.2rem + 0.4rem,
  holds the bars). The "Commands" label stays put while lanes scroll.
- "More lanes" affordance (only when lanes > 2), three cues at once so it reads at a glance:
  1. an always-visible thin scrollbar (`overflow-y: scroll`, thin, series-2 thumb on a filled track);
  2. a fade to the surface color along the bottom edge while more lanes are below;
  3. a chip bottom-left, `▾ N more lanes`, with N = lanes not yet visible; it updates as you scroll and disappears at the end.
  The scroller uses `overscroll-behavior: contain` so reaching the end does not scroll the page.

## Glued tooltip on scroll (revision 3)
Bug in the previous sample: the tip was `position:fixed` and stayed put while the page or the Commands section scrolled.
- The tip stays `position:fixed` but is re-placed from the bar's live `getBoundingClientRect()` on every scroll event, using one
  capturing `scroll` listener on `window` (which catches both window scroll and the Commands section's own scroll) plus `resize`.
- If the bar is scrolled completely out of the Commands section's visible area, or out of the viewport, the tip is closed. A partly
  clipped bar keeps the tip, glued to the visible part (anchor top = max(bar top, section top)).
- Hover bridge, hide delay, "+N more" expand, scrollable list, Enter/ArrowDown into the tip and Esc all still work.
- Checked in headless Chrome with a scripted run (hover opens the tip, "+N more" expands it, page scroll moves the tip with the bar,
  scrolling the bar's lane out of the Commands section closes the tip, "more lanes" chip text is empty at the end of the scroll).
  Real pointer travel and keyboard focus were not exercised.
- Phase 2 note: the product `<Tip>` (`MonitorPage.jsx:226-255`) needs the same anchor-to-element behavior for the overlay bars only,
  i.e. keep a ref to the bar and recompute on scroll rather than storing a fixed x/y.

## Notes and open points for the approver
- "Duration" in a machine line is that machine's own start to end (or now), not the shot span.
- The status word stays in each machine line (operator confirmed).
- The chart-point tooltip's command list is untouched (out of scope).
