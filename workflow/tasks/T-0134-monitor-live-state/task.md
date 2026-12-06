---
id: T-0134
title: monitor-live-state
state: merged
touches: [internal/fleet/series.go, internal/fleet/observe.go, internal/monitor/jobs.go, internal/monitor/ingestor.go, internal/panel/monitor.go, internal/evidence/archive.go, internal/evidence/sync.go, internal/evidence/binary_sync.go, web/src/hooks/useMonitor.js, web/src/lib/monitorChart.js, web/src/pages/MonitorPage.jsx, web/assets/dist/app.js]
tests: [server]
after: [T-0133]
shares: {}
model: {codex: "gpt-6.1-sol high"}
---

## Why

Every machine message can schedule Monitor live and config GETs. The separate sample feed already pushes data, but can skip a batch and does not carry configuration or overlays.

## What to build

### Backend

- Register `monitor.samples`, `monitor.config` and `monitor.overlays` with T-0133. For samples, use the Series owner and assign stable point identities and a monotonic ingestion cursor. Bind snapshots and range reads to their cursor. Reuse ingest deduplication to cover normal retries and partial sink failures. Keep the agent ACK and persistence contract. A late capture timestamp cannot hide a new arrival from cursor recovery. Keep legacy `/ws/monitor` and `/api/monitor/live` compatible.
- Coalesce new points for subscribed scopes into at most one batch per second on the healthy path. Include distinct points and failures rather than collapsing a series to its final reading. Bound encoded batch bytes, frames, outstanding data, retained points and inactive series keys. Split an oversized batch into bounded pieces with a coherent completion boundary, or signal backpressure recovery. Include server time in the live snapshot and subsequent clock-bearing responses, including an idle or empty feed, so the chart can advance and expire points without fetching for time. Neither healthy pushes nor safety checks repeatedly send a full window. Support a visible 60 s bootstrap, a single older-band backfill into 600 s of retention, and gap recovery by cursor or the missing retained range. Older data is recoverable from the configured durable store when available and compatible with the live query, or explicitly marked unavailable.
- Use the existing config projection and publish changes to defaults, jobs, targets, intervals, assignments and relevant Monitor agent availability or stall state. Notify from successful Jobs commits so project-created jobs and rollbacks are covered. Ignore unrelated worker events and unchanged values. Make this a reusable topic for Projects.
- Publish overlay rows and stable time-bin deltas from one-shot command transitions, evidence archive changes and window expiry. Include shot linkage, exclude PTYs and preserve unknown packet counts and bins. Reuse metadata-only archive reads. Add a reusable archive-change signal for Evidence covering visible legacy and binary commits and manifest imports, plus backup-restore changes including partial application. Coalesce changes by affected machine/session. Avoid per-sample config recomputation and archive rescans.

### Frontend

- Adapt `useMonitor` and the page to T-0133. Remove the machine-event GET debounce, duplicate hello/visibility recovery and dedicated Monitor socket on the supported path. Select fallback per topic. Share any legacy composite snapshot request and apply only the fields whose topic is on the legacy adapter. Use shared revision and request fencing for config and overlays. Merge samples and the older-band backfill by stable identity without replacing newer points, metadata or full overlay context. Derive rolling sample counts, last-reading data and success rate from the buffer.
- Preserve the local 1 s render tick, server-anchored clock, Pause copy, follow/pan/zoom, legend filters, stale or unavailable feedback, config changes and draft guards. Return to live without overlapping recovery requests. Keep sample demand scoped to the Live view and reuse config where selectors need it.

## Out of scope

Monitor History and Grafana queries, agent probe timing, packet decoding and chart redesign.

## Done means

- A multi-agent burst delivers bounded new-sample batches only to interested clients and at most one batch per second in healthy operation. Config mutations, command lifecycle and late evidence update their own views. Network inspection shows no repeated full-window GET and no event-triggered config or live GET on the supported path.
- Verify initial paint, backfill during live delivery, pause and resume, clock skew, a disconnect longer than 70 s, delayed and duplicate batches, overflow, unknown counts, and old-server fallback. Recovery preserves the retained chart and reports unrecoverable gaps.

## Facts this brief relies on

- `web/src/hooks/useMonitor.js:164–180` loads 60 s then 600 s and defines a tail refresh and config loader. `web/src/hooks/useMonitor.js:198–226` and `web/src/hooks/useMonitor.js:243–253` show the debounce, render tick, safety poll and shell callbacks. `web/src/hooks/useMonitor.js:267–282` handles the sample socket.
- `internal/fleet/series.go:28–32` specifies ten-minute retention and a per-series cap. `internal/fleet/series.go:136–140` shows that the legacy feed can skip a batch. `internal/monitor/ingest.go:25–29` gives the default 1 s flush.
- `internal/panel/monitor.go:240–264` includes only started non-PTY commands in the live overlay. `internal/panel/monitor.go:500–506` describes metadata-only counts and unknown intervals.
- `internal/fleet/project.go:239–251` creates a Monitor job and applies interval overrides outside the Monitor handlers. `internal/evidence/binary_sync.go:435–451` commits binary objects and imports a manifest.

## Notes for the doer

Run `scripts/test.sh server`, `node --test web/src/lib/monitorChart.test.mjs` and `npm --prefix web run build`. Verify and commit regenerated `web/assets/dist/app.js` with the task changes. Use an isolated fixture and record request, frame and byte counts in the task log.
