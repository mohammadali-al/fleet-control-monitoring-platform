## 2026-12-07 — Monitor Live history recovery and coverage fixes

Implemented T-0143 within the brief's `touches` plus new test and helper modules:

- `internal/panel/live_monitor_samples.go`:
  - Extended `monitorSamplePiece` with `server_now`, `from`, `to`, `covered_from`, and `loss` fields so complete reads (including cold-start empty cuts) are distinguished from degraded cuts (`capacity`, `retention`, `before_series_start`, `oversized_point`), while keeping all pieces in a paged cut consistent and preserving retained points and stable point IDs.
  - Updated `monitorSampleBand` and `monitorSampleStream` to evaluate coverage against the requested band, retention horizon, durable store + `Series` start boundary, and future/expired cursors (returning `410 history_expired` once an older band no longer overlaps retention or the cursor is ahead of the series, while keeping `409 snapshot_expired` and `503` transient errors distinct).
- `web/src/lib/liveStore.js`:
  - Tracked monotonic `baseline` and `baselineCursor` on append entries (incremented on baseline replacement and `discardData`), passed them to adapter `present`, and added `resolveHistory(desc, baseline)` gated by `entry.adapter?.reconcilesHistory` so only Monitor clears `historyLost` and restores `ready` transport status after recovery or aging out while other append clients keep their existing status contract.
- `web/src/lib/monitorLive.js` and `web/src/hooks/useMonitor.js`:
  - Registered the `'monitor.samples'` adapter with `reconcilesHistory: true` and moved Monitor Live backfill/retry/gap-interval reconciliation into `createMonitorLiveController`.
  - Kept baseline boundary coverage separate from advancing append cursors, bounded retries (`[1000, 2000, 4000]` ms) for transient failures/timeouts/expired pages while overlapping retention, re-anchoring on `410` to pushed cursors, fencing late completions across genuine baseline resets, tracking unresolved gap intervals (including inside the recent 60 s) until repaired or aged out past 600 s retention, and separating legacy fallback tracking for per-topic compatibility.
- Rebuilt `web/assets/dist/app.js` via `npm --prefix web run build`.
- Added deterministic regression suites in `internal/panel/live_monitor_samples_test.go` and `web/src/lib/monitorLive.test.mjs`.

Verification commands and exact results:

1. `npm --prefix web install` — exit 0 (installed 9 packages into gitignored `web/node_modules`).
2. `npm --prefix web run build` — exit 0; generated `assets/dist/app.js` (702.4kb) and `assets/dist/app.css` (48.2kb) in 54ms (`git status` shows only `web/assets/dist/app.js` modified among dist outputs).
3. `go vet ./...` — exit 0, no diagnostics.
4. `scripts/test.sh server` — exit 0 (23s; `cmd/fleet-server` 0.825s, `internal/panel` 21.489s, remaining server/shared packages ok).
5. `go test -count=1 -race ./internal/panel -run TestMonitorSample` — exit 0 (4.094s; 4 tests including `TestMonitorSampleSnapshotBandsAndEmptyColdStart`, `TestMonitorSamplePartialCutsCoverageAndStableIDs`, `TestMonitorSamplePaginationExpiryAndCursorValidation`, and `TestMonitorSampleLiveStreamAppendLateArrivalAndReset` passed with `-race`).
6. `node --test web/src/lib/*.test.mjs` — exit 0; 62 tests passed, 0 failed across all web lib suites including `liveStore.test.mjs`, `monitorChart.test.mjs`, and `monitorLive.test.mjs` (115.889ms).
7. `git diff --check` — exit 0.

<!-- wf: commits=HEAD tests=vet:pass,server:pass,panel-race:pass,web-tests:pass,web-build:pass left=none -->
