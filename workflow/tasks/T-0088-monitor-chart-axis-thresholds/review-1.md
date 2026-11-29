# T-0088 review-1 — rendering design (encoding is LOCKED, not re-opened)

Scope: confirm only the RENDERING approach. No application code was written. Brief facts were checked against
the merged code: `monitorChart.js:155` (`pointBackgroundColor: color`), `:262` (`beginAtZero`), `:237`
(`ySuggestedMax` doc), `:173-191` (warn/danger markers), `MonitorPage.jsx:607` (Live `ySuggestedMax`), and
`:1080` (History) all hold. Chart.js is the vendored v4.4.4.

## Summary of choices

| Topic | Choice |
|---|---|
| Background zones | **Inline Chart.js plugin** (`beforeDraw`, canvas-drawn). NOT a CSS backdrop. |
| Dot fill vs border | Per-point **arrays** built in `buildDatasets` (fill = band color, border = agent color). |
| Threshold colors | New theme-aware vars `--rt-1..4` + `--rt-zone-alpha` in `components.css`, read via `readPalette()`. |
| Live Y floor | `ySuggestedMax = rawMax <= 3500 ? 3500 : ceil(rawMax*1.15 / 500) * 500`; keep `beginAtZero`. |
| History | Same dot/zone/legend rendering **only when the metric is `latency_ms`**; axis logic untouched. |

## (a) Part A — Live Y-axis floor

- Add to `monitorChart.js`: `export const LIVE_Y_FLOOR_MS = 3500;` and
  `export function liveYSuggestedMax(rawMaxMs) { return rawMaxMs <= LIVE_Y_FLOOR_MS ? LIVE_Y_FLOOR_MS : Math.ceil((rawMaxMs * 1.15) / 500) * 500; }`.
- `MonitorPage.jsx:607` becomes `ySuggestedMax: liveYSuggestedMax(rawMaxMs)` (replaces
  `Math.max(10, rawMaxMs * 1.15)`). The `10` seed on `rawMaxMs` (`:454`) can stay; it is harmless under a 3500 floor.
- Keep the `suggestedMax` mechanism (already plumbed `Page -> MonitorChart.jsx -> o.scales.y.suggestedMax`, and
  it is what the reference app uses). In Chart.js 4 `suggestedMax` only ever RAISES the scale top: the effective
  max is `max(dataMax, suggestedMax)`, so there is no clipping risk and no new `yMax` prop is needed for Live.
  `beginAtZero: true` stays (`monitorChart.js:262`).
- Two deliberate deviations from the literal formula `max(3500, dataMax*headroom)`; both are to meet the
  operator check ("max is at least 3.5 s and only scales higher when a value EXCEEDS 3.5 s"):
  1. The 1.15x headroom is applied only when a value actually exceeds 3500. Literal `max()` would already lift the
     axis at a 3.4 s value (3.4 x 1.15 = 3.91 s), i.e. scale before any value exceeds 3.5 s.
  2. Above the floor the top is rounded UP to a 500 ms step. The Live window slides, so a raw `dataMax*1.15`
     would still change every tick as peaks scroll out; the quantization makes it move in coarse steps only.
  Supervisor: if you prefer the literal `Math.max(3500, rawMax*1.15)`, it is a one-line swap; say so at confirm.
- Ticks: `maxTicksLimit: 6` over a 3500 span yields 0/1000/2000/3000 plus the 3500 bound, which lines the tick
  labels up with the threshold boundaries. No `stepSize` forced.
- History: `monitorChart.js` and `MonitorChart.jsx` handle `ySuggestedMax`/`yMax` generically, so History
  (`MonitorPage.jsx:1080`, `yMax` for ok/loss) is untouched. The 3500 floor lives only in the Live model.
- Paused / now-window: the floor is a pure function of the (frozen-while-paused) `mss`, so pausing, the `win`
  change, and the `renderNow` stability logic (`nowKey`) are unaffected.

## (b) Background zones — plugin, aligned to `chartArea`

**Choice: inline plugin `monThresholdZones`, registered next to `crosshairPlugin` in `createMonitorChart`.**

Why plugin, not a CSS backdrop:
- A CSS layer would need `chartArea` plus the Y scale pixel mapping pushed into DOM (ResizeObserver + a React
  state round-trip) on every resize, every Y-rescale (data above the floor; History metric/zoom change), and every
  theme change. That is a second source of truth and a frame of mis-alignment on each.
- A plugin reads `chart.chartArea` and `chart.scales.y.getPixelForValue()` at draw time, so it is correct by
  construction on every `chart.draw()`: resize (Chart.js re-layouts, then draws), data/axis updates, History
  zoom/brush windows, pause (nothing moves), and theme change (`update(model)` is re-called with the re-read palette
  and redraws). No DOM measurement, no extra effects. It also survives canvas export/screenshots.
- It does not perturb the DOM command overlay and History brush, which already key off `area()`; the fixed
  `PLOT_INSET_L/R` and `layout.padding` are unchanged.

Drawing:
- Hook `beforeDraw` (Chart.js 4 calls `clear()` first, then `beforeDraw`, then scales/grid, then datasets), so zones
  sit UNDER the gridlines, axis labels and all series/markers.
- For each band `[lo, hi)` of `[0,1000) [1000,2000) [2000,3000) [3000,+inf)`: clamp to `[y.min, y.max]`, convert with
  `getPixelForValue`, clamp to `[a.top, a.bottom]`, skip if height <= 0, then
  `ctx.save(); ctx.globalAlpha = palette.rtAlpha; ctx.fillStyle = palette.rt[i]; ctx.fillRect(a.left, top, a.right - a.left, h); ctx.restore();`.
  The top band runs to `chartArea.top` whatever the scale max is. Because the Live max is >= 3500, the red zone is
  always at least partly visible.
- Faint: `--rt-zone-alpha` 0.10 dark / 0.12 light (tune in `check-app`; the target is that agent strokes at
  `--agent-1..8` remain the dominant element). Fill only; no new hairlines (the existing grid already marks 1/2/3 s).
- The plugin is gated by a model flag `model.thresholds` (true = draw). Plugin reads the model lazily via `getModel()`
  exactly like `crosshairPlugin` does with `getPalette()`.
- Units: bands are in **ms**, which matches the Live Y axis and History `latency_ms` (`scale = 1`).

## (c) Dot fill vs border, per point

- In `buildDatasets` (opts gains `thresholds: boolean`), after `thin(data, MAX_LINE_POINTS)`, build parallel arrays
  from the THINNED data (so lengths always match):
  `const band = (d) => d.y == null ? null : rtBand(d.y)` where `rtBand(ms) = ms > 3000 ? 3 : ms > 2000 ? 2 : ms > 1000 ? 1 : 0`
  (reference: `v > 1s` orange, so exactly 1000 ms stays green).
  - `pointBackgroundColor` = `thinned.map(d => band color)` and `pointHoverBackgroundColor` = same array.
  - `pointBorderColor` = agent `color` (scalar, unchanged), `pointBorderWidth: 1.25`, `pointHoverBorderWidth: 2`.
  - `y == null` (gap entries) get a transparent entry; they are never drawn anyway.
  - When `thresholds` is false (History non-latency metrics) the fill stays the agent color, i.e. today's behaviour.
- Arrays (not scriptable callbacks): resolved by index with no per-draw closure over the palette, and they are
  rebuilt whenever `datasets` is, which is already tied to `palette` in the page memos.
- **The line is not recolored.** `borderColor`, `backgroundColor` (line), `borderDash` are untouched.
- Radius needs to grow slightly so the fill stays visible inside a 1.25 px agent ring: today `pointRadius` is 2
  only when `data.length <= 24`, and 0 otherwise. Proposed: `<= 24 -> 3`, `25..150 -> 2.5`, `> 150` -> per-point
  radius array `[band == 0 ? 0 : 2.5]`, so a dense series shows only its NON-green (slow) dots and stays uncluttered.
  This matters because Live typically has more than 24 points, in which case today there are no dots at all and the
  operator's "each dot colored by response time" would be invisible. (Supervisor: this dot-visibility rule is a
  rendering detail, not an encoding change; flag it if you want it dropped.)
- Marker datasets are unchanged: non-2xx stays `rectRot` r5 with `palette.warn` fill; failed stays `crossRot` r6
  `palette.danger`. A non-2xx response that has a latency still has its normal threshold-filled line dot UNDER the
  diamond (diamond is `order: 1`, line `order: 2`).

## (d) Threshold colors (theme-aware CSS vars)

Defined in `components.css` next to `--agent-*` (not aliased to `--warn`/`--danger`, so a theme edit to the reserved
markers can never silently collapse them into the scale). Values start from the reference
(`#3fb950 / #f3d34f / #ef8b3c / #c8342f`) and are nudged for dark/light surfaces.

| var | dark | light | meaning |
|---|---|---|---|
| `--rt-1` | `#3fb950` | `#1a7f37` | <= 1000 ms green |
| `--rt-2` | `#f3d34f` | `#b8860b` | 1000-2000 ms "orange" |
| `--rt-3` | `#ef8b3c` | `#c2570c` | 2000-3000 ms darker orange |
| `--rt-4` | `#d6453d` | `#a3231f` | > 3000 ms red |
| `--rt-zone-alpha` | `0.10` | `0.12` | zone fill opacity |

Notes and an honest collision assessment (CIELAB dE76 computed against the reserved marker colors):
- Reserved: dark `--warn #f59e0b`, `--danger #ff2a3c`; light `--warn #a65e00`, `--danger #c92a2a`.
- dE to warn: dark rt-2 31, rt-3 21; light rt-2 20, rt-3 16. dE to danger: dark rt-4 22; light rt-4 14.
  So colour ALONE is not a strong separator for the orange/red bands against the two reserved markers (they are the
  same hue family by definition of a severity scale). The separation is therefore structural, and this is the
  design intent:
  1. **Shape/size:** thresholds are small filled circles (r 2.5-3, agent ring); non-2xx is a larger rotated square
     (r 5, warn fill); failed is a cross (r 6, width 2). No overlap in glyph.
  2. **Position:** failed probes sit on the y=0 baseline, whereas a red (> 3 s) dot is by definition high on the axis.
  3. **Order:** markers are drawn on top (`order` 0/1 vs 2).
  4. The legend already labels the markers separately.
- Reference naming note: the reference README calls the 1-2 s band "orange" but its actual swatch (`#f3d34f`)
  renders yellow-gold; I follow the swatch (it is also the farthest from `--warn` amber in dark). The brief's label
  "orange" is kept in text. If you want a true orange for 1-2 s, `#f0a030` is available but moves dE-to-warn to ~8
  (not recommended).
- Contrast of the dot fill vs its surface (WCAG): dark 4.3-12.9, light 3.1-7.1; the rt-2 light value is the weakest
  (3.1), which is acceptable for a non-text graphical mark with an agent-colored ring.
- Color is never the only channel: severity is also carried by vertical position on the axis and by the zone bands,
  so red/green deficiency does not lose information.
- `readPalette()` (monitorChart.js:48) adds `rt: [--rt-1..4]` and `rtAlpha: parseFloat(--rt-zone-alpha)` with the
  same fallbacks style as the existing vars. `useChartPalette()` already re-reads after a theme switch.

## (e) Live AND History

- Both go through `buildDatasets` and `createMonitorChart`, so a single `thresholds` flag drives dots, zones, and the
  legend key.
- **Clarification needed (not an encoding change):** History can plot `ok`, `loss` (%), and `status` (HTTP code), where
  ms bands would be meaningless (100 % availability would paint as red). The flag is therefore
  `thresholds = (live) || history.metric === 'latency_ms'`. For the other metrics History keeps today's agent-colored
  dots, draws no zones, and the legend hides the Response-time key. Supervisor please confirm.
- Legend key: a new group in `ChartLegend` between "Probes" and the marker glyphs, titled "Response time", with four
  NON-interactive spans (not toggle buttons): round swatch `background: var(--rt-N)` plus the range text
  `<= 1 s`, `1-2 s`, `2-3 s`, `> 3 s` (use the typographic `≤`/`–` as `≤`/`–` escapes). It renders when a
  new `thresholds` prop is true; `role="group"` `aria-label="Response time thresholds"`. CSS: `.mchart-rt` flex row
  and `.mchart-rt__dot` (0.7rem circle, `border-radius: 50%`) in `components.css`.

## Files to change in the build phase

- `web/src/lib/monitorChart.js` — `LIVE_Y_FLOOR_MS`, `liveYSuggestedMax`, `RT_BANDS`/`rtBand`, palette `rt`/`rtAlpha`,
  per-point fill/radius arrays in `buildDatasets` (+ `thresholds` opt), `monThresholdZones` plugin, `thresholds` in the
  `update(model)` contract.
- `web/src/components/MonitorChart.jsx` — `thresholds` prop forwarded into the model; legend "Response time" group.
- `web/src/pages/MonitorPage.jsx` — Live: `liveYSuggestedMax`, pass `thresholds` to `buildDatasets`, `MonitorChart`,
  `ChartLegend`; History: `thresholds = history.metric === 'latency_ms'` at the same three places.
- `web/assets/css/components.css` — `--rt-1..4`, `--rt-zone-alpha` (dark + light), legend key styles.
- `web/assets/dist/app.js`, `web/assets/dist/app.css` (and `web/dist/index.html` if the build touches it; built
  bundles are free) — rebuilt with `web/build.sh`.
- This folder: `log.md`, plus `review-1.md`.

## Verification plan (build phase)

`scripts/build.sh`, `scripts/test.sh server`, `check-app` on Monitor Live and History in both themes: zones align to
the plot box after window resize and theme toggle; paused chart keeps zones fixed; Y max shows 3500 with values
< 1 s and grows only past 3.5 s; History `latency_ms` shows dots/zones/key and History `ok` shows none.

## Open items for the supervisor confirm

1. Axis math: the "exceeds 3.5 s" + 500 ms quantized form above vs literal `max(3500, raw*1.15)`.
2. History thresholds only for `latency_ms` (not ok/loss/status).
3. Dense-series dot rule (non-green-only dots above 150 points) vs keeping the 24-point cutoff.
4. Accept structural (shape/position) rather than hue-only separation from the reserved markers (dE table above).
