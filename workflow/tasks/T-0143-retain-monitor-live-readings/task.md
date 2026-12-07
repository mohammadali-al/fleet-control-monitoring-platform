---
id: T-0143
title: retain-monitor-live-readings
state: merged
touches: [internal/panel/live_monitor_samples.go, web/src/hooks/useMonitor.js, web/src/lib/liveStore.js, web/assets/dist/app.js]
tests: [server]
after: [T-0134]
shares: {}
model: {codex: "gpt-6.1-sol high"}
---

## Why

Monitor Live can show a fresh, healthy tail with a mostly empty window and a persistent older-readings warning. The sample hook treats a failed or partial older-band read as final, and both the hook and the shared store can keep reporting history loss after delivery resumes. The backend can return a partial time band when the in-memory journal starts late or loses coverage. The older-band request ends 60 s before its cursor, so a hole inside the recent bootstrap also needs recovery.

## What to build

### Backend

- Keep the 60 s bootstrap, cursor-based append/replay, and bounded paged older band. Make Monitor sample cuts distinguish a complete read (which can be empty) from a cut with missing or unverified coverage. Report coverage against the requested time band and cursor, including degradation from journal retention or capacity. The presence of a durable store and a band starting before the current Series prove only that the in-memory cut cannot answer for that interval. Return the retained rows from a partial cut with the same stable point identities.
- Keep coverage and cursor consistent across pages. Preserve the existing append limits, rate limit, and legacy route. A transient request or pagination failure must remain distinguishable from expired or irrecoverable coverage.

### Frontend

- Keep the coverage of the completed bootstrap and older-band reads separate from the latest append cursor. Use the same baseline boundary for the two cuts or verify that recovery covers the seam if the cursor advances. Merge backfilled rows into the retained sample buffer by point ID while pushes continue. Use a bounded retry for failed or expired reads while their requested time still overlaps retention, and re-anchor against a fresh baseline when the old cursor can no longer be used. Record coverage only from accepted data and keep points already recovered.
- Detect a genuine new recovery baseline independently of normal cursor advancement. Repair the retained ranges affected by each reset or reconnect, including missing coverage inside the recent 60 s. Fence late completions so the cursor captured before a reset cannot satisfy recovery for the next baseline. Preserve stable identities, distinct captures in the same display millisecond, and current series metadata.
- Show the older-readings message for an unresolved loss that still affects retained coverage. Keep loading, temporary transport failure, and empty successful coverage distinct. Clear the warning when coverage is repaired or ages out and restore healthy transport status after successful recovery. Keep any shared-store change scoped to Monitor's use so existing append clients keep their status contract.

## Out of scope

- The gap-cause design samples and their UI, chart restyling, Monitor History and Grafana, config and command overlays, and agent scheduling, probes, or flushing.
- Durable-store rehydration of exact live points from scalar history metrics, changes to point identity or storage schema, and larger global live-state limits.

## Done means

- A healthy fixture with readings throughout the last 600 s paints up to 60 s on bootstrap, then shows the rest after backfill while new readings arrive. After a cold start with no earlier readings, genuine new samples progressively fill the selected window. Check 60 s and 10 min, switching between them, and confirming that visible readings and rolling counts agree. Normal steady-state delivery has no older-readings warning and makes no repeated full-window requests.
- A transient older-band failure or timeout followed by success recovers the band even when pushes advanced the head during the request. A complete empty band does not raise a loss warning. A partial cut retains the recovered portion and identifies missing coverage. Verify multi-page reads and a failed later page.
- Successful replay preserves the buffer. Exercise two separate history-expiration events in one Live session, including a reset while an older read is in flight. Recover every available sample, keep points already displayed, and verify that a real unresolved loss is reported and the warning clears after repair or expiry. Include late arrivals and replay overlap so counts do not duplicate.
- Pause, resume, pan, server-clock anchoring, and the per-topic old-server fallback continue to work. Record the initial, append, older-band and repair cursor and time bounds for the regression fixture.

## Facts this brief relies on

- `web/src/hooks/useMonitor.js:7-8,150-156,160-172,175-192,289-298` uses 600,000 ms of server-clock retention, subscribes to `monitor.samples` while Live is active, merges newly seen piece keys into a separate chart buffer, and prunes on the local one-second tick. Any new piece with `incomplete` sets `historyGap`.
- `web/src/hooks/useMonitor.js:219-250,271-287,320-326` gates initial backfill on a ready sample view (or legacy data), requests the older band scoped to the last exposed key, and merges a matching reply with `addPoints(older, true)`, including retained points from incomplete pieces. Missing items, a cursor mismatch, incomplete pieces, failures and timeouts can all set `historyGap`. The finally block sets `filled.current = last?.[0] ?? 'legacy'` even on failure. Later reads are gated by `samples.error === 'history_expired'`, a changed last key, and `!gapChecked.current`. The banner tests `historyGap || sampleState.error === 'history_expired'`.
- `web/src/lib/liveState.jsx:11-33` exposes the shared store through `useSyncExternalStore`. `web/src/lib/liveStore.js:51-56,141-152,169-174,225-273,323-369,422-466` distinguishes baseline replacement, HTTP-after merges, and ordered append patches. A 410 for `after` sets `historyLost` and falls back to a baseline. Publishing healthy data still exposes `stale/history_expired` while that flag is set, and discarding the entry data clears it. Append-tail eviction bounds the store rows, which are separate from Monitor's retained point buffer. `web/src/lib/liveWire.js:63-72,80-126` validates the cut across pages and returns the collected map after the last page.
- `internal/panel/monitor.go:34-37,64-74` wires the dedicated sample snapshot handler and defines the 60 and 600 s windows. `internal/panel/live_monitor_samples.go:111-152,180-208,223-250,269-287` uses ingestion cursor ranges for append recovery. The initial HTTP snapshot takes the recent band, and the special scope requests the older band `[cursor time - 600 s, cursor time - 60 s)` through the same ingest cursor. Both read `Series`. The handler rejects an invalid or expired band cursor and marks the cut incomplete when `o.Store != nil && from.Before(cut.Started)`.
- `internal/fleet/series.go:40-46,109-118,250-259,273-307` sets a default 10 min retention subject to 64,000 arrivals and 12 MiB of estimated arrival bytes. Cursor queries check the retained ingestion floor. Capture-time bands clamp the lower bound to the current retention horizon and check the capacity-eviction timestamp. `internal/monitor/store.go:103-121,255-273` stores scalar readings with timestamps and series labels. The persisted history handler uses `Store.QueryRange` at `internal/panel/monitor.go:335-346`.
- `internal/panel/live_monitor_views.go:54-61,71-94,154-160` projects command and packet bins across 600 s independently of probe sample coverage. The legacy 70 s tail and 600 s compatibility request are in `web/src/hooks/useMonitor.js:47-55,153-157,233-234,253-269`. The legacy sample response is also an in-memory `Series.Snapshot(since)` at `internal/panel/monitor.go:172-179`.
- `web/src/pages/MonitorPage.jsx:591-595,698-710,749-770,916-934,1675-1692,1800-1807` keeps the window selection local, filters the retained points by the active job and display bounds, and computes availability from the visible points. `web/src/lib/monitorChart.js:438-442,504-543` keeps the full selected axis span, unions old and incoming IDs, and retains the most recent 64,000 points when over the client cap.

## Notes for the doer

- Add focused deterministic regressions for the monitor snapshot/range and the hook's recovery lifecycle using synthetic data, controlled clocks or transport events, and fixed cursor boundaries. Verify the supported and legacy paths on an isolated fixture.
- Record response status, cursor, returned sample timestamp bounds, and coverage when diagnosing a short slice. The reported UI alone does not identify whether the backend sent a partial band, the browser rejected a read, or recovery never retried. Avoid inferring missing readings from point density or availability.
- Use the server test group and the relevant web live-state and chart tests. Regenerate the tracked web bundle as part of implementation and record the verification in the task log.
