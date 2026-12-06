# T-0117 log

## Implementation (doer, Claude)
Part A: `serverNowFrom(ref, clientNowMs)` (monitorChart.js) + `serverClockRef {serverNowMs, recvClientMs}` in
`useMonitor`, set from each snapshot's `d.now`; hook exposes `serverNow()`. `MonitorPage` `renderNow`/`nowRef`
(init, tick, pause-resume, return-to-live) now use `serverNow()`; WS append cutoff and the mergeLiveSeries
cutoff use server time (`snapNowMs - MAX_RETAIN_MS`). Before the first snapshot it falls back to `Date.now()`;
a 503 reset clears the reference. A viewer clock minutes off no longer decides in-window/retained points.

Part B: `loadFull` = 60 s paint, then one 600 s background backfill (open, job create/update/delete, 503
recovery). `loadTail` = `window=70` with `{tail:true}` for 30 s fallback, WS reconnect, visibilitychange,
/ws/events reconnect + debounced refresh, and pause-resume; series merge by `t` (mergePoints). `MonitorPage`
no longer forces `setFetchWin(600)` nor has the 600 repair effect (hook still exports `win/setWin/loadLive`).
The display 60/10 min selector is untouched and reads the retained buffer.

Decision (brief gap): `commands`/`intervals` in the snapshot are window-dependent on the server (intervals
split the request window; per-command `interval_packets` is index-aligned). Replacing them with a 70 s tail
response would shrink the 10-min overlay context, so `mergeTailSnapshot` (monitorChart.js, unit-tested) keeps
`intervals` and per-interval packets from the last full snapshot, merges commands by session (tail wins on
status/totals, expired finished ones dropped), and new sessions arriving via a tail get null per-interval
packets. Overlay interval data is therefore refreshed only on the full path; no server change was made.

Checks: build.sh ok; monitorChart.test.mjs 11/11; test.sh server see footer. Bundle app.js rebuilt (css not).

<!-- wf: commits=PENDING left=- tests=server:pass blocked=no -->
