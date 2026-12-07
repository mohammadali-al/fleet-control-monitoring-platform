## Doer entry

Migrated the `Machines` registry (`useMachines`) and token-enrollment views (`MachinesPage` enrollment table + pending token status) onto the T-0133/T-0141 live-state pipeline (`machines`, `enroll.machines`, and private `enroll.token`), while keeping legacy HTTP endpoints (`/api/machines`, `/api/enroll/*`) and the enrollment TLS listener compatible.

### Backend (`internal/enroll`, `internal/fleet`, `internal/panel`, `cmd/fleet-server`)
- **`internal/enroll/tokens.go`, `enroll.go`, `api.go`**:
  - Added an opaque 256-bit `Handle` (`json:"handle"`) to minted tokens and `mintResponse` without modifying the existing short `Code` or long redemption `Token`.
  - Added server-side deadline timers (`TokenTTL`) and bounded terminal grace timers (`TokenGrace`, default 5m) with mutex fencing against concurrent redemption so `used` / `expired` states never regress, and published `used` + `machine_id` only after `Enroll` commits and persists.
  - Added `AuthorizeToken(handle, operator)` (enforcing both the capability handle and `CreatedBy == operator`, including when the shared `"operator"` identity is in use), `TokenStatusByHandle(handle)`, `Machine(id)`, `OnTokenRelease`, `ExpireDue`, and `Close`.
  - Kept handle, code, and redemption secret out of logs and legacy/new URLs/frames.
- **`internal/fleet/fleet.go`, `cmd/fleet-server/enroll.go`**:
  - Added `Manager.SetEnroll` / `EnrollService` (wired in `newEnroll`, cleaned up in `Manager.Close`) and `MarkDirty(EventMachineConnection, ...)` on `Delete` and `ServiceControl`.
  - Wired `enroll.Config.OnTokenEvent` to `bus.MarkDirty("enroll_token", handle)` in `cmd/fleet-server/enroll.go` and closed `svc` if `svc.Listen` fails.
- **`internal/panel/live_enroll.go`, `internal/panel/api.go`**:
  - Registered `enroll.machines` (exposing `meta.enabled` to distinguish disabled vs supported-but-empty, reusing `enroll.Machine` projection/order/online-stopped/specs, reconciling on enroll, stop/start, reachability, detach, decommission, and delete, and coalescing only meaningful row revisions).
  - Registered private `enroll.token` (requiring valid handle in `live_subscribe.scope` / `X-Live-Scope` HTTP header and matching issuing operator, rejecting `?scope=` in URLs, rejecting `X-Live-Scope` on other streams, returning `"status"` rows without handle/code/secret, and evicting unreferenced projections and snapshot cuts upon grace-period handle release).
  - Note: `internal/panel/ws.go` did not require edits because `wsLiveEvents` already handles `live_subscribe` JSON `scope` frames without URLs or logging scopes.

### Frontend (`web/src`, `web/assets/dist/app.js`)
- **`web/src/lib/api.js` & minimal outside-`touches` edit in `web/src/lib/liveWire.js`**:
  - Allowed `options.headers` in `api()` and added `adapter.scopeHeader` support (10-line change in `web/src/lib/liveWire.js`) so `readLiveSnapshot` sends `enroll.token`'s handle in `X-Live-Scope` rather than `?scope=` in the URL.
- **`web/src/lib/enrollLive.js`, `web/src/hooks/useEnrollToken.js`**:
  - Registered `enroll.machines` (with legacy `/api/enroll/machines` + `/ws/events` fallback) and `enroll.token` (`scopeHeader: 'X-Live-Scope'`).
  - Added `useEnrollToken` (observing only the current pending token, releasing on terminal state, new mint, or unmount, and falling back to the sole `/api/enroll/tokens/{code}` legacy adapter on `unsupported_stream` or mint responses without `handle`) and `reconcileLiveTopic` for common post-action recovery without double-subscribing.
- **`web/src/hooks/useMachines.js`**:
  - Moved onto `useLiveState('machines')`, preserving the exact return shape, summary counts, `serverVersion`, `noBackend`, `error`, `loading`, `refresh`, `setRefreshPaused`, and 30s local `setTick` for relative timestamps (retiring the 30s HTTP poll). Existing callers across routes and `useMachineDetails`'s drawer contract + immediate list seed remain intact.
- **`web/src/pages/MachinesPage.jsx` & `web/assets/dist/app.js`**:
  - Replaced `refreshEnrolled`, `refreshEnrolledSoon`, `checkEnrollToken`, the 15s table interval, 3s token interval, and `/ws/events` table refetches on the supported path with `useLiveState('enroll.machines')`, `useEnrollToken`, and `reconcileLiveTopic`. Kept the 1s local expiry countdown, disabled enrollment UI, and action feedback, and fenced late mint responses.

## Verification

- **Request-count, privacy & fallback checks**:
  - Verified in `internal/panel/live_enroll_test.go` and `web/src/lib/enrollLive.test.mjs` that unrelated machine events / fleet-update bursts cause 0 `enroll.machines` revision bumps and 0 table or token-status HTTP GETs, and `reconcileLiveTopic` skips redundant GETs when push has landed.
  - Verified `enroll.token` rejects URL `?scope=`, missing/wrong `X-Live-Scope`, wrong operator (`bob` vs `alice`), and shared `"operator"` without the handle; verified handle, code, and redemption secret never appear in URLs, WS frames, or captured logs.
  - Verified `enroll.machines` disabled (`enabled: false`) vs supported-but-empty (`enabled: true`), legacy `/api/enroll/machines` fallback, and sole legacy `/api/enroll/tokens/{code}` fallback on `unsupported_stream` or handle-less mint responses.
- **`npm --prefix web run build`**: passed (`assets/dist/app.js` 688.4kb, `assets/dist/app.css` 48.2kb).
- **`./scripts/test.sh server`**: passed across all server packages (`cmd/fleet-server` 1.526s, `internal/enroll` 5.200s, `internal/fleet` 8.842s, `internal/panel` 21.047s, and all other internal packages).
- **`go test -race -v -run "TestMintHandle|TestTokenScheduled|TestTokenConcurrent|TestEnroll|TestEnrollLiveEndToEnd" ./internal/enroll/... ./internal/panel/... ./cmd/fleet-server/...`**: passed with 0 races (`internal/enroll` 5/5, `internal/panel` 4/4, `cmd/fleet-server` 1/1).
- **`node --test web/src/lib/*.test.mjs`**: passed 51/51 tests (including 5 new suites in `web/src/lib/enrollLive.test.mjs`).

<!-- wf: commits=HEAD left=- tests=server:pass,enroll-race:10/10,web-unit:51/51,build:pass blocked=no -->
