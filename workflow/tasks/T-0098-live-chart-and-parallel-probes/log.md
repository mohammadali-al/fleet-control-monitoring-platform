## 2026-11-30 — Build phase

Implemented the approved review-1.md design in commit
`4c7c84719d213e1bf400c07983d5895d00cc395b` on `task/T-0098`.

- Live chart: 24rem default and 20rem on narrow/short viewports, with a 16rem
  History override. Reserved control space also accommodates coarse-pointer
  button sizing. Added Live, horizontal pointer dragging, horizontal/Shift-wheel
  panning, quarter-window keyboard panning, pointer capture and listener/frame
  cleanup. Vertical wheel scrolling remains available.
- Separated the 600s fetch window from the local 60s/5min/10min viewport. Bounds
  include retained failed and legend-hidden samples of the selected job. Incoming
  data preserves detachment; retention expiry clamps it. Pause copies the bounded
  retained series and metadata; Resume preserves follow/detached intent; Live
  resumes and anchors to a fresh wall clock. KPIs, datasets, twelve tooltip ranges
  and command markers use the visible bounds. Preserved T-0088 threshold zones,
  colours/dashes/markers, zero baseline, 3500ms axis floor and plot insets.
- Probe engine: immediate and fixed-ticker asynchronous dispatch, per-target
  outstanding bound `ceil(timeout/interval)+2`, nonblocking overload admission,
  internal sequence/start envelopes and ordered output. Sequence and start time
  are captured together at worker start so goroutine scheduling cannot reverse
  their timestamp order. Engine timestamps override prober timestamps. Retiring
  ownership survives removal/re-add; one pending replacement coalesces Apply
  calls, starts after worker/emitter drainage, and never waits under the engine
  mutex. Shutdown joins all owners and drops cancelled work.
- Added cadence/near-timeout/full-timeout overlap, start timestamp, ordering,
  saturation, reconfiguration, callback-drain, shutdown and unknown-prober tests.
  Added eight framework-free Node tests for viewport behavior, Pause isolation,
  wheel units, chronological rendering and T-0088 threshold/inset regressions.
  Rebuilt and committed both app.js and app.css. No hook, History semantic zoom,
  ingest/flush/protocol or minimum-interval changes.

Checks (each required check was run as its own command):

- `gofmt -l .`: pass, empty output.
- `go vet ./...`: pass.
- `go build ./...`: pass.
- `go test -race ./internal/probe`: pass, 11.181s, no race reports.
- `scripts/test.sh server`: pass for all packages in the server group.
- `./web/build.sh`: pass; used existing node_modules, no npm ci. The first build
  caught a duplicate local variable name; renamed the viewport variable and
  rebuilt successfully.
- `node --test web/src/lib/monitorChart.test.mjs`: pass. Also ran the file directly
  to confirm all eight individual tests pass (the sandboxed test runner reports
  the file as one aggregate test).
- `git diff --check`: pass.

An initial plain probe-suite run could not bind its local HTTP test listener
inside the sandbox. The required race and server suites passed with sandbox
escalation for their isolated fixtures. No live hosts were used.

Browser verification was unavailable: no check-app script exists in this checkout,
and workflow/project.yml still declares app_check start/shot/stop as TBD. The
browser interaction/theme/responsive checklist remains for supervisor/operator
verification; no browser run is claimed.

Design deviations: none. No hook refused an action. Left pre-existing untracked
prompt/log files and the approved review-1.md unchanged and unstaged. No task
state, supervisor-owned records or other task folders were changed. No background
processes or temporary directories remain from this run.

<!-- wf: commits=4c7c84719d213e1bf400c07983d5895d00cc395b left=none tests=gofmt:pass,vet:pass,build:pass,probe-race:pass,server:pass,web-build:pass,node:8/0,check-app:unavailable blocked=no -->
