---
id: T-0098
title: live-chart-and-parallel-probes
state: merged           # draft | ready | running | blocked | review | changes | merged | closed
touches: [internal/probe/probe.go, internal/probe/probe_test.go, web/src/components/MonitorChart.jsx,
          web/src/lib/monitorChart.js, web/src/pages/MonitorPage.jsx, web/assets/css/components.css,
          web/assets/dist/app.js, web/assets/dist/app.css]
tests: [server]
after: []
shares: {}
model: {codex: "gpt-6.1-sol high"}
operator_check: "Monitor Live chart: (1) the default chart is noticeably TALLER; (2) you can scroll/pan back through time on the live chart while still choosing the window (60 s / 5 min / 10 min), and a 'Live' button appears when you've scrolled off the latest, which jumps back to the live-following view; the window selector keeps working. (3) Probes run in PARALLEL / fire-and-forget: a probe that is slow or times out no longer delays the next scheduled probe or the other probe types — each probe fires on schedule and its result is plotted at its own time."
---

## Why

Operator feedback on the Live monitor:
- The chart is too short; the default height should be larger.
- You can't scroll back through time on the Live chart — it's locked to the now-window. It should be
  pannable (while keeping the 60 s / 5 min / 10 min window selector), with a **"Live" button** that appears
  once you've scrolled away from "now" and snaps back to live-following (like the reference app).
- Probes don't fire truly independently: each target's loop uses a ticker and (appears to) await each probe,
  so a slow probe — e.g. one that runs to its full timeout ("context deadline exceeded") — delays that
  target's next probe. Probes should fire on schedule regardless of how long any single probe takes
  (fire-and-forget), each result plotted against its own start time.

**Reference to study (the operator specifically wants the doer to consult it):**
`/home/bierellow/ASec/PT/Mellat/RES/uptime-monitor` — it implements both behaviors well: "fire one request per
interval, fire-and-forget, so a slow response never delays the next" (each sample carries a seq + start time),
and the live chart with a scroll-away + **Live** re-attach button. Read `app/app.py` (the `_loop`/`_do_request`
fire-and-forget pattern) and `app/templates/index.html` (the chart's live button, `latestX`/`earliestX`,
window handling).

## What to build

**Front-end (`MonitorChart.jsx`, `monitorChart.js`, `MonitorPage.jsx`, `components.css`) — Live chart:**
1. **Taller default height:** increase `.mchart { height: 16rem }` (`components.css:577`) to a clearly larger
   default (propose the value in the design); keep it responsive.
2. **Scroll / pan back in time + Live button:** let the operator pan the Live chart back through history
   (drag/scroll), which detaches it from the now-anchored follow. Show a **Live** button (reference-style)
   when detached; clicking it re-attaches to live-following (min = now − window, max = now). The existing
   window selector must keep working in both follow and panned modes. **Also change the window options to
   60 s / 5 min / 10 min** (the operator's requested set) — they are currently **60 s / 2 min / 5 min**
   (`MonitorPage.jsx:1365`). Reconcile with the existing **Pause** control and the threshold-zone/axis logic
   from T-0088.

**Back-end (`internal/probe/probe.go`) — parallel / fire-and-forget probing:**
3. Make each target's probe fire on its interval **without waiting for the previous probe to finish**: a probe
   that takes up to its full `timeout` must not delay the next tick or block other probe types. Fire each
   probe concurrently (bounded appropriately), and ensure each **result is timestamped at its start** so it
   plots at the right moment (mirror the reference's seq + start-time approach). Keep the existing
   per-target goroutine model (`Engine.Run` `:214`, `go e.runLoop` `:261`, `runLoop` ticker `:265-267`) and
   the result-reporting path intact; don't double-count or reorder results, and don't leak goroutines on
   target removal / shutdown.

## Out of scope

- The History tab (it already has semantic zoom), the job model/edit, the chart encoding (T-0088), ingest
  reliability (T-0090/95), the flush cadence (T-0094).
- Changing probe frequency semantics or adding sub-second intervals.

## Done means

- Default Live chart is taller; pan-back works with a Live button to re-attach; window selector works in both
  modes; no regression to Pause, threshold zones, axes, legend, or the command overlay.
- A slow/timing-out probe does not delay subsequent probes or other probe types (test it: a prober that
  sleeps near the timeout must not shift the others' cadence); results carry correct start-time timestamps;
  no goroutine leak on reconfigure/shutdown (`go test -race` clean for the probe package).
- `gofmt`/`go vet`/`go build`/`scripts/test.sh server` green; bundle rebuilt (`web/build.sh`).

## Facts this brief relies on

- Probe engine: `internal/probe/probe.go` — `Engine.Run` (`:214`) starts one `go e.runLoop` per target
  (`:261`); `runLoop` uses `time.NewTicker(interval)` (`:265-267`) and calls the prober each tick (confirm
  whether it awaits the probe before the next tick — that's the blocking to remove).
- Live chart: height `.mchart { height: 16rem }` (`web/assets/css/components.css:577`); the live model is
  now-anchored (`web/src/lib/monitorChart.js`, Live min/max = now−window / now, paused freezes it);
  `MonitorChart.jsx` wraps the Chart.js instance; window selector + Pause live in `MonitorPage.jsx`.
- Reference app: `/home/bierellow/ASec/PT/Mellat/RES/uptime-monitor` (`app/app.py`, `app/templates/index.html`).
- Chart library: Chart.js 4.4.4 (vendored, T-0083).

## Notes for the doer

- **Design-first:** this is a non-trivial UX interaction (pan + Live re-attach, reconciled with Pause/window)
  plus a concurrency change. First READ the reference app above and the current code, then write `review-1.md`
  covering: the new Live height value; the pan/scroll + Live-button interaction and how it coexists with
  Pause + the window selector + live follow; and the fire-and-forget probe scheduling (how a probe fires
  without blocking the ticker, how results are timestamped at start, concurrency bound, and leak-safety on
  reconfigure/shutdown). STOP for supervisor review before coding.
- Use the UI/UX reference repo `https://github.com/nextlevelbuilder/ui-ux-pro-max-skill` for visual polish;
  keep the terminal/hacker skin. Panel UI language English.
