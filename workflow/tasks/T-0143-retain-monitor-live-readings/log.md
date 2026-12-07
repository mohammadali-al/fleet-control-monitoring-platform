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

## 2026-12-07 — Fix 5 reviewer-verified defects on top of 3c410a4

Reviewer confirmed the core fix (latch removed, retries, point retention, Monitor-scoped `historyLost` clear) and found 5 remaining defects. All fixed within `touches` plus the free helper/test files; one minimal edit was required outside `touches` (noted below).

1. **Reset interval tracked and repaired, incl. the recent 60 s** (`web/src/lib/monitorLive.js`): `ingestSamples` now snapshots the previous baseline's last coverage (`priorEnd`) BEFORE `prevPieceNow` is overwritten, and the dead no-op comment block now records the reset gap `[priorEnd, newStarted)` as a real unresolved interval. The backend piece carries a new `started` boundary and all coverage is clamped to `>= started`, so a fresh Series' complete-empty reads can no longer erase the lost span (which spans into the recent 60 s the older read never covers).
2. **Reads fenced at reset + replacement baseline recognised** (`monitorLive.js`): a `fence` token (bumped on every observed history reset, now detected from the store's `history_expired` error BEFORE the replacement baseline arrives, not only on a numeric baseline bump) aborts the in-flight older read and makes any late completion a no-op. New-baseline detection is by identity (epoch + `baselineCursor`), not `data.baseline > activeBaseline`, so a cache-recreated store entry at baseline 1 still re-anchors and backfills instead of skipping it.
3. **Unverified coverage kept distinct from confirmed loss** (`monitorLive.js` + `internal/panel/live_monitor_samples.go`): transient 503 retry-exhaustion no longer adds a warning-raising gap (it records a pending re-anchor and advances `coveredBaseline` so a real reset gap still ages out, but raises no persistent warning). The backend marks `before_series_start` cuts `unverified: true`; the client covers the verified portion silently and only confirmed loss (`capacity`/`retention`/reset-gap-without-store) warns — so a cold start with an empty durable store no longer warns.
4. **Every page served from one coherent cut** (`internal/panel/live_snapshot.go` [outside `touches` — minimal change], `internal/panel/live_monitor_samples.go`): `putCut` now returns the snapshot actually bound to the token (the stored cut on a dedup hit), and both handlers serve page 1 from that stored snapshot, so a retry or second reader of the same cursor can no longer splice a fresh page 1 onto cached later pages.
5. **Reset test fixed + race exercised** (`web/src/lib/monitorLive.test.mjs`): replaced the server-impossible `p-gap-repaired` fixture with in-band time bounds; added a held-request harness so a pre-reset older read delivers a LATE success and is proven fenced; added regressions for a confirmed reset-gap loss that ages out, cache re-entry at a lower baseline number, and (in `live_monitor_samples_test.go`) same-cursor pagination coherence plus `unverified` vs confirmed-loss assertions.

Verification commands and exact results (sockets are not blocked in this sandbox — httptest-based server tests ran normally):

1. `go vet ./...` — exit 0, no diagnostics.
2. `scripts/test.sh server` — exit 0; `cmd/fleet-server` 1.122s, `internal/panel` 18.344s, all other server/shared packages ok.
3. `go test -count=1 -race ./internal/panel -run TestMonitorSample` — exit 0 (4.428s) with `-race`.
4. `npm --prefix web run build` — exit 0; regenerated `assets/dist/app.js` (703.1kb), `assets/dist/app.css` (48.2kb); `git status` shows only `web/assets/dist/app.js` among dist outputs.
5. `node --test web/src/lib/*.test.mjs` — exit 0; 63 tests passed, 0 failed (incl. 8 `monitorLive.test.mjs` cases).

Note: `internal/panel/live_snapshot.go` is outside the brief's `touches`; the change there is the minimal shared `putCut` signature update required by defect 4 (the generic snapshot path shares the same bug), with both callers updated.

<!-- wf: commits=HEAD tests=vet:pass,server:pass,panel-race:pass,web-tests:pass,web-build:pass left=none -->

## 2026-12-07 — Fix 6th defect: no false "healthy" on a reset after backfill

Independent reviewer found one more defect (the earlier 5 confirmed correct and kept).

- **Premature history-resolve when a reset arrives after the older-band backfill already completed** (`web/src/lib/monitorLive.js`): once Baseline 1 was fully backfilled (`coveredBaseline>=activeBaseline`, `gaps=[]`), a 410/`history_expired` reset made `updateGapState` fire `resolveHistory(oldBaseline)` immediately — clearing the old baseline's `historyLost` before the replacement baseline established coverage, so the UI flashed falsely healthy across the whole `older:c2` fetch (and any transient 503 retries) until the loss finally re-surfaced.
- **Fix (one line of intent):** added a `resetPending` flag — set on the observed `history_expired` edge, cleared when the replacement baseline (new epoch/cursor identity) arrives — and gated `resolveHistory` on `!resetPending`, so the prior baseline's warning is held until the new baseline + its older read actually re-establish coverage. Scoped to Monitor exactly as before.
- **New regression** (`web/src/lib/monitorLive.test.mjs`): "a reset after the older-band backfill completed does not flash healthy before the replacement baseline recovers" — fully backfills Baseline 1 (`coveredBaseline=1`, `gaps=[]`), then drives a 410 reset and asserts `samplesDesc.error` stays `history_expired` / `liveError` stays non-empty through the 410, a `tick()`, Baseline 2's boot, and a transient 503 on `older:c2`, going healthy only once `older:c2` resolves cleanly. Verified it fails without the guard and passes with it.
- Rebuilt and committed `web/assets/dist/app.js`.

Verification (sockets not blocked here):
1. `go vet ./...` — exit 0, clean.
2. `scripts/test.sh server` — exit 0 (panel + all server/shared packages ok).
3. `go test -count=1 -race ./internal/panel -run 'TestMonitorSample|TestLive'` — exit 0 (5.135s) with `-race`.
4. `npm --prefix web run build` — exit 0; regenerated `assets/dist/app.js` (703.1kb) / `app.css` (48.2kb).
5. `node --test web/src/lib/*.test.mjs` — exit 0; 64 tests passed, 0 failed (9 `monitorLive.test.mjs` cases).

<!-- wf: commits=HEAD tests=vet:pass,server:pass,panel-race:pass,web-tests:pass,web-build:pass left=none -->

## 2026-12-07 — Fix 7th defect: no false "healthy" when a reset supersedes a baseline mid-recovery

Independent reviewer re-checking the `resetPending` fix found a related hole (the 6th fix 5c12094 kept).

- **Premature history-resolve while a replacement baseline's own fetch is still pending** (`web/src/lib/liveStore.js`, `web/src/lib/monitorLive.js`): once a baseline had an outstanding loss/gap, a *second* 410 could leave the controller's `resetPending` false — either because its `!expiredNow` clear fired on a transient error of the replacement fetch, or because `expiredSignal` was already true (a lingering gap) so the 2nd reset produced no edge at all. When the prior gap then aged out during that window, `resolveHistory(oldBaseline)` cleared `historyLost` on the baseline being torn down, flashing a false "healthy" when the replacement snapshot finally landed (before its older read ran).
- **Fix (one line of intent):** gate `liveStore.resolveHistory` on `!entry.skipAfter` — a post-410 re-fetch is outstanding until the replacement baseline snapshot lands, so the warning is held until coverage is actually re-established (robust to both missing-edge and transient-failure paths; Monitor-scoped via the existing `reconcilesHistory` guard). Also tightened the controller's `resetPending` clear to only fire on a genuine healthy recovery (`status === 'ready' && !data.historyLost`), not on a transient failure of the replacement fetch.
- **New regression** (`web/src/lib/monitorLive.test.mjs`): "a second reset while a prior gap ages out holds the warning until the new baseline recovers" — Baseline 2 carries a confirmed reset gap (historyLost set), the gap is advanced to near aging, a 2nd 410 arrives (no `expiredNow` edge, `resetPending` stays false), the Baseline 3 snapshot fetch fails transiently (503), and the reset-1 gap ages out in that window; asserts the UI is not falsely healthy (and specifically not `{status:'ready', error:null}`) until Baseline 3 + its older read establish coverage. Verified it FAILS without the `skipAfter` gate and PASSES with it.
- Rebuilt and committed `web/assets/dist/app.js`.

Verification (sockets not blocked here):
1. `go vet ./...` — exit 0, clean.
2. `scripts/test.sh server` — exit 0.
3. `go test -count=1 -race ./internal/panel -run 'TestMonitorSample|TestLive'` — exit 0 (7.522s) with `-race`.
4. `npm --prefix web run build` — exit 0; regenerated `assets/dist/app.js` (703.2kb) / `app.css` (48.2kb).
5. `node --test web/src/lib/*.test.mjs` — exit 0; 65 tests passed, 0 failed (10 `monitorLive.test.mjs` cases).

<!-- wf: commits=HEAD tests=vet:pass,server:pass,panel-race:pass,web-tests:pass,web-build:pass left=none -->
