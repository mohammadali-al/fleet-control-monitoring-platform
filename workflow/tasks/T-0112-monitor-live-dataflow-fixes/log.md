# T-0112 log

## Doer entry
Implemented merge-not-replace live data flow. Added pure `mergePoints` / `mergeLiveSeries` in
`web/src/lib/monitorChart.js` (dedup by t, sort, cutoff trim; nulls untouched). `useMonitor.js`: `loadLive`
merges into the buffer; 5 s poll removed; resync only on ws reconnect, visibilitychange (one merge + one
render) and a 30 s slow fallback; single 1 s render driver gated on `!paused && !document.hidden`
(ws batches just mark dirty); ws append dedups/sorts/trims on every batch. 503 branch still resets.
MonitorPage contract (`seriesMapRef`, `renderTick`, `liveSnapshot`) unchanged. Unit test added in
`monitorChart.test.mjs` (9 pass). Bundle rebuilt via `cd web && node build.mjs`. `scripts/test.sh server`
passes. No headless-browser harness exists, so no check-app.

<!-- wf: commits=pending left=web/node_modules tests=server:pass blocked=no -->
