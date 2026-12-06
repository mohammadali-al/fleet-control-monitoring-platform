# T-0116 review-1 (Phase 1: sample for approval)

Sample: `workflow/design/samples/T-0116-overlay-group-by-shot.html` (real Monitor markup and real
stylesheets, synthetic data, no network). Open it in a browser; hover or focus the bars in the
Commands row. Below the chart are static copies of three tooltip variants. The grouping and tooltip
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
Uses the existing `.tip` with the existing first-line-bold, rest-plain `tipLines` rendering; no new
tooltip component. The grouped tip adds `.tip--shot` (max-width 36rem instead of 20rem, because each
machine line is long).
1. Bold line: the command if identical on every machine (clipped to 60 chars, as today), else
   `N machines, M commands`.
2. Summary: `N machines · <earliest start> to <latest end | now> · <K running | all finished>`.
3. Up to 5 machine lines. Order: running first, then latest end first, so the machines still doing
   something are never hidden by the cap.
   - Same command: `wrk-05 · ended HH:MM:SS · 67 s · finished · 1,963 packets`
   - Running: `wrk-06 · running · 118 s · running · 3,340 packets`
   - Different commands: the command (clipped to 30 chars) follows the machine name.
   - Unknown packets stay unknown: `packets n/a`, never 0 (T-0106 rule). Phase 2 reuses `c.packets` and the
     `interval_packets` handling; per-interval text is not repeated per machine in the grouped tip.
4. `+N more` when the shot has more than 5 machines.
- A one-machine shot keeps today's lines: command, `machine · N s (running)`, packets line.

## Notes and open points for the approver
- Bars of different shots can overlap in time (a running shot spans to now); like today, the later
  marker sits on top. The sample avoids overlap for legibility; no stacking or lanes are proposed.
- "Duration" in a machine line is that machine's own start to end (or now), not the shot span.
- Status text duplicates "running"/"finished" for scanability; the approver may prefer dropping the
  `ended HH:MM:SS` or the status word to shorten lines.
- The chart-point tooltip's command list is untouched (out of scope).
