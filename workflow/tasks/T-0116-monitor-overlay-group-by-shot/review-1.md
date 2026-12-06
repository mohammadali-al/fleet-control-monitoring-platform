# T-0116 review-1 (Phase 1: sample for approval)

Revision 2 replaces the single sample with two variants that differ only in how overlapping shots are
drawn. Both use the real Monitor markup and stylesheets, synthetic data, no network.
- Variant A, lanes: `workflow/design/samples/T-0116-overlap-lanes.html`
- Variant B, on-top: `workflow/design/samples/T-0116-overlap-ontop.html`

Open either in a browser; hover or focus the bars in the Commands row. Below the chart are static copies of
four tooltip states (collapsed, expanded, differing commands, single machine). Both samples include an overlap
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

## Overlapping shots: the two variants
"Overlapping" means two separate shots whose time ranges overlap (shot B launched while shot A is still running).
- Variant A, lanes: bars are assigned greedily by start time to the first lane whose previous bar has already ended.
  The `.ovl` row grows to `lanes * 1.6rem + 0.3rem` (CSS var `--lanes`), each bar gets `--lane` for its top offset.
  Nothing is occluded; end-ticks and running tails of every bar are fully visible. In the sample the whole row is 2 lanes.
  Cost: the overlay row changes height as shots overlap, which shifts content below it (and the row's height is
  data dependent); many concurrent shots grow it further (a cap with scroll would be needed past about 4 lanes).
- Variant B, on-top: the single 2rem row is unchanged; later bars are drawn over earlier ones in DOM order, with a
  translucent fill (`--series-2` at 16%) so the overlap region reads darker, a thin surface-colored left edge where a later
  bar starts over an earlier one, and the hovered or focused bar raised (`z-index:2`). Cost: a short bar fully inside a
  long one hides the long bar's ticks and running tail beneath it, and the tick marks of the lower bar are only partly
  visible through the translucent fill; the raise-on-hover helps but the occluded bar is still harder to target.

Recommendation: Variant A (lanes). Per-machine end-ticks and the running tail are the new information in this task, and
on-top drawing hides exactly those whenever shots overlap, which is the normal case for a running shot. Lane count is
small in practice, and the only layout cost is a taller Commands row only while shots actually overlap. Variant B is the
fallback if a fixed-height row matters more.

## Notes and open points for the approver
- "Duration" in a machine line is that machine's own start to end (or now), not the shot span.
- The status word stays in each machine line (operator confirmed).
- The chart-point tooltip's command list is untouched (out of scope).
