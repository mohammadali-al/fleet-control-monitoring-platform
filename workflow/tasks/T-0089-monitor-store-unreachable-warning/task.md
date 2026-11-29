---
id: T-0089
title: monitor-store-unreachable-warning
state: ready            # draft | ready | running | blocked | review | changes | merged | closed
touches: [internal/monitor/store.go, internal/monitor/store_test.go, internal/fleet/observe.go,
          internal/panel/monitor.go, internal/panel/monitor_test.go, web/src/pages/MonitorPage.jsx,
          web/src/hooks/useMonitorHistory.js, web/assets/css/components.css,
          web/assets/dist/app.js, web/assets/dist/app.css]
tests: [server]
after: []
shares: {}
model: {claude: "sonnet high"}
operator_check: "When the monitor store (VictoriaMetrics) is configured but UNREACHABLE: (1) fleet-server logs a clear startup warning naming the address (visible in journalctl), and (2) the Monitor → History tab shows an actionable banner like 'monitor store unreachable at 127.0.0.1:8428 — ensure VictoriaMetrics is running (e.g. run upgrade-server.sh)' instead of a raw query error. The existing 'not configured' message (store address empty) is unchanged, and when the store is reachable History works normally."
---

## Why

An operator whose monitor store is down gets no useful signal: History either errors with a raw
VictoriaMetrics message or shows empty, with no hint of the cause or fix. This is exactly the field case
2026-11-29 — VM was never installed/running, so History was broken while nothing said why. Today only two
paths exist: **not configured** (`FLEET_MONITOR_STORE_ADDR` empty → `o.Store == nil` → `monHistory` returns
`notConfigured`, `internal/panel/monitor.go:237-238`; UI message `MonitorPage.jsx:1473`), and **configured**
(queries hit VM and surface raw errors on failure). There is no distinct, actionable signal for
**configured-but-unreachable**, and no startup warning. Add both.

## What to build

1. **VM store reachability check (`internal/monitor/store.go`).** Add a lightweight `Health`/`Reachable`
   method (e.g. GET `<baseURL>/health`, short timeout) returning a clear error when VM can't be reached, and
   a helper to **classify a query error as "unreachable"** (connection refused / DNS / timeout / dial error /
   5xx) versus a genuine query error (4xx like a bad selector). Do not change the query/write paths.
2. **Startup warning (`internal/fleet/observe.go`).** After opening the VM store when `Addr != ""`
   (`:79-82`), run the reachability check once and, if it fails, `log.Warn` a clear line naming the address
   (e.g. "monitor store unreachable at <addr>; History will be empty until VictoriaMetrics is reachable —
   run upgrade-server.sh"). **Do not fail startup** — VM may come up later. (Optional, keep simple: a periodic
   re-check that logs recovery; only if cheap.)
3. **Actionable History error (`internal/panel/monitor.go` `monHistory`).** When a history query fails
   because the store is unreachable (per the classification above), return a distinct, operator-friendly
   payload/status (e.g. a typed `store_unreachable` error with the address) rather than the raw VM text. Keep
   `not configured` (store nil) and genuine query errors as they are.
4. **History banner (`MonitorPage.jsx`, `useMonitorHistory.js`, `components.css`).** Render the unreachable
   case as a clear, actionable banner ("monitor store unreachable at <addr> — ensure VictoriaMetrics is
   running (e.g. run upgrade-server.sh)") in the same place the current history error / not-configured
   message shows; keep the existing "not configured" copy for the empty-address case.

## Out of scope

- Installing/starting VictoriaMetrics (that's the deploy scripts), the Live tab (in-memory, not VM), ingest,
  retention, the job model/edit, the charts.
- Auto-reconnect/backoff beyond an optional cheap periodic re-check; no new config knobs.

## Done means

- Configured-but-unreachable: a startup `log.Warn` names the address, and History shows the actionable
  banner (not a raw VM error); startup still succeeds.
- Not-configured and reachable-normal behavior unchanged.
- Tests: the store's unreachable-classification helper; `monHistory` returns the distinct unreachable
  signal when the store errs as unreachable (httptest server that refuses/500s) vs a normal query.
- `gofmt`/`go vet`/`go build`/`scripts/test.sh server` green; bundle rebuilt (`web/build.sh`).

## Facts this brief relies on

- VM store opened only when `Addr != ""`: `internal/fleet/observe.go:79-82` (`NewVMStore`); `Store` is
  `monitor.HistoryStore` (`:40`), nil ⇒ "not configured". `*slog.Logger` available on the manager (`:44`).
- `monHistory` returns `notConfigured("the monitor history store")` when `o.Store == nil`:
  `internal/panel/monitor.go:236-238`; route `GET /api/monitor/history` (`:38`).
- VM store has `baseURL` and does HTTP `query_range`/`export`; errors are surfaced raw today
  (`internal/monitor/store.go`, `queryMatrix` ~`:458-490`). VM exposes `/health`.
- Front-end shows a "not configured" message at `web/src/pages/MonitorPage.jsx:1473`; history errors via
  `historyError` state.

## Notes for the doer

- Keep it a focused reliability/UX change: classify unreachable vs query error, warn once at startup, show
  one actionable banner. Don't over-engineer reconnection.
- This touches `MonitorPage.jsx`; if T-0086/T-0088 are unmerged, expect to rebase/resolve there — coordinate
  ordering with the supervisor.
