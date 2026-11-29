---
id: T-0088
title: monitor-chart-axis-thresholds
state: merged           # draft | ready | running | blocked | review | changes | merged | closed
touches: [web/src/lib/monitorChart.js, web/src/components/MonitorChart.jsx, web/src/pages/MonitorPage.jsx,
          web/assets/css/components.css, web/assets/dist/app.js, web/assets/dist/app.css]
tests: [server]
after: []
shares: {}
model: {claude: "sonnet high"}
operator_check: "Monitor Live chart: the Y axis has a FIXED floor — its max is at least 3.5 s (3500 ms) and only scales higher when a value exceeds 3.5 s, so it no longer rescales constantly on small values. Response-time THRESHOLD coloring (from the uptime-monitor reference) is applied: each data dot is colored by its response time (green <1s, orange >1s, darker >2s, red >3s), the chart has faint threshold background zones, and the legend shows the threshold key. (Agent identity stays the line color; probe stays the line style.)"
---

## Why

Two monitor-chart refinements requested by the operator, building on T-0083 and the reference app
`/home/bierellow/ASec/PT/Mellat/RES/uptime-monitor`:
1. The Live Y axis currently auto-scales to the data (`beginAtZero` + a data-driven `ySuggestedMax`), so with
   small values it keeps rescaling and the chart "breathes". The operator wants a **fixed floor** like the
   reference (`suggestedMax: 3.5`): the max should be **at least 3.5 s**, scaling up only when data exceeds it.
2. The reference colors the series by **response-time thresholds** (green/orange/red). The operator wants that
   severity coloring on the **data dots, the chart background, and the legend**, so slow responses stand out at
   a glance.

## What to build

**Part A — fixed Live Y-axis floor (`monitorChart.js`, the Live model in `MonitorPage.jsx`).**
- Live chart: set the Y max to `max(3500ms, dataMax * headroom)` — a hard floor of **3.5 s** that only grows
  when a value exceeds 3.5 s. Keep `beginAtZero`. (History keeps its metric-driven scaling; this floor is the
  Live/response-time view.)

**Part B — response-time threshold coloring (reference `uptime-monitor`).**

**Encoding is LOCKED by the supervisor (do NOT re-decide it; implement exactly this).** Three dimensions,
three channels, so nothing is lost with multiple agents:
- **Agent → line stroke color** (`--agent-1..8`, unchanged from T-0083) **+ a thin agent-colored dot border**
  (so each dot still ties to its line). Identity stays on the line.
- **Probe type → line dash style** (HTTP solid, TCP dashed, ICMP dotted, DNS dash-dot; unchanged from T-0083).
- **Response time → threshold color**, applied to:
  - **Dot FILL:** each point filled by its band color (currently dots are agent-colored at `monitorChart.js:155` — change the FILL to threshold, keep the BORDER agent-colored).
  - **Background ZONES:** faint horizontal bands across the plot area (green up to 1s, orange 1–2s,
    dark-orange 2–3s, red above 3s) so the severity scale is always visible behind the lines — a Chart.js
    background/zones plugin or a CSS-layered backdrop aligned to `chartArea`. Keep them **faint** (low
    opacity) so saturated agent line strokes stay readable on top.
  - **Legend THRESHOLD key:** four swatches + their ranges, alongside the existing agent-color and probe-style keys.
- Thresholds (ms): **≤ 1000 green · 1000–2000 orange · 2000–3000 darker orange · > 3000 red** (match the
  reference). Define as theme-aware CSS variables in `components.css`.
- **Do NOT recolor the line stroke by threshold** (that would make two agents on the same probe
  indistinguishable). The line stays agent-colored; only dots/background/legend carry threshold color.
- Apply the threshold coloring to **both Live and History** charts (consistent); Part A's fixed floor is Live only.

## Design-first scope (narrowed)

The encoding above is decided — `review-1.md` does NOT re-open it. The design phase only needs to confirm the
**rendering approach**: how the background threshold zones are drawn and kept aligned to `chartArea` across
resize/zoom and both themes, how dot fill-vs-border is applied per point, exact threshold color values that
stay clear of the reserved failed-red / non-2xx-amber markers, and the Part A axis-floor math. Write that to
`review-1.md` and STOP for a quick supervisor confirm before coding.

## Out of scope

- The job model, backend, ingest/storage, the job form/edit, the command overlay, History semantic zoom.
- Changing what metric History plots or its axis (Part A's floor is the Live response-time axis only).

## Done means

- Live Y axis never shows a max below 3.5 s and grows only when data exceeds it; no constant rescaling on
  small values; no regression to History scaling or the paused/now-window behavior.
- Dots, background zones, and a legend threshold key all reflect the thresholds; agent identity (line color)
  and probe style are preserved.
- Threshold colors are theme-aware (light/dark) and don't collide with the reserved failed-red / non-2xx-amber
  markers.
- Bundle rebuilt (`web/build.sh`); `gofmt`/`go vet`/`go build`/`scripts/test.sh server` green.

## Facts this brief relies on

- Y axis today: `beginAtZero: true` (`web/src/lib/monitorChart.js:262`), data-driven `ySuggestedMax` in the
  model (`:237`); no fixed floor.
- Dots/line colored by AGENT today: `borderColor`/`backgroundColor` = agent color (`:141,149-150`),
  `pointBackgroundColor` = agent color (`:155`); agent palette `--agent-1..8` (`:16-17,45,58`).
- Reserved marker colors to avoid reusing: failed = `palette.danger` (`:173-191`), non-2xx = `palette.warn`.
- Reference thresholds: `uptime-monitor/app/README.md` "Colour thresholds" (<1s green / >1s orange / >2s dark
  orange / >3s red) and `app/templates/index.html` (`segment.borderColor` by value, `suggestedMax:3.5`,
  `scales.y.ticks` units).

## Notes for the doer

- **Design-first (narrowed):** the encoding is LOCKED (see Part B) — do NOT re-decide it. `review-1.md` only
  confirms the rendering approach (background-zone drawing + chartArea alignment across resize/zoom/theme,
  dot fill-vs-border, exact threshold colors clear of the reserved markers, Part A axis-floor math); STOP for
  a quick supervisor confirm before coding.
- Keep the terminal/hacker skin; use the reference app for the exact threshold feel. Panel UI language English.
