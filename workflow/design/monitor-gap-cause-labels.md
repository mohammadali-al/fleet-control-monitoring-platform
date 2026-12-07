# Monitor Live — no-data gap cause labels (DEFERRED)

**Status: DEFERRED / parked (2026-12-07).** Idea captured and skipped for now; may revisit.
Sample mockup: [`samples/monitor-gap-cause-samples.html`](samples/monitor-gap-cause-samples.html)
(self-contained, current dark theme).

## The idea

On the Monitor > Live response-time chart, an interval with no data point gives the operator no way to
tell **why**. Three distinct causes we wanted to distinguish visually:

- **(a) Agent offline** — the monitor agent's connection was down during that interval.
- **(b) No active job** — no monitor job was scheduled/active during that interval.
- **(c) Loading** — data for that interval exists but has not been backfilled/loaded yet.

## Why it's deferred — feasibility findings (verified against the code)

Only **(c) Loading** is representable with today's data, and **only as a transient**. (a) and (b)
currently both manifest as an **identical blank gap** and cannot be reliably told apart without new
backend/feed signals.

- **Loading is transient-only.** The one older-band fetch is tracked by a single in-flight controller
  (`web/src/hooks/useMonitor.js`, `backfill.current`) and applied once via `addPoints(older, true)` after
  all pages arrive. Normal operation fills interior holes continuously via **late appends** (the server
  "intentionally ignores capture times"; `addPoints` merges by ID and re-sorts by time), and there is
  **no per-point pending signal**. So a *persistent* per-gap "Loading" overlay would churn and mislead —
  show "Loading" only while the older-band request is in flight.
- **Agent offline is not in the Monitor feed.** The view only has *current, point-in-time* agent state
  (`web/src/pages/MonitorPage.jsx:1160-1181`, `a.state === 'online'/'offline'`), not a per-interval
  connection history. That history lives in the watchdog/registry (`watchdog.hosts` stream), which Monitor
  does not consume.
- **No-active-job is only partially inferable.** The feed carries the current active job + its `CreatedAt`
  (`internal/monitor/jobs.go:199`); a single active job exists system-wide (`jobs.go:46`). There is **no
  per-interval job-active timeline** — only intervals before the current job's `CreatedAt` could be shaded
  "no job yet." Pause/delete/recreate history is not surfaced.

## What shipping it would need (when we return)

1. **Agent offline:** emit per-interval agent-connection intervals into the monitor feed, or correlate the
   `watchdog.hosts` connection history client-side.
2. **No active job:** emit job-active intervals (start/stop timeline) into the feed.
3. **Loading:** implement as a brief transient tied only to the in-flight older-band fetch (not a standing
   per-gap overlay).

## Related

Not to be confused with [T-0143](../tasks/T-0143-retain-monitor-live-readings/task.md) (retain monitor
live readings / fix the sticky "older readings unavailable" bug), which is a separate, active correctness
fix. This gap-cause labelling is a UX feature deferred on top of a correctly-backfilling chart.
