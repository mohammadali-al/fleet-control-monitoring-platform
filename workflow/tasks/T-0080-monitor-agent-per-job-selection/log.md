## T-0080 — monitor-agent-per-job-selection (2026-11-28)

- Raised `MaxTargetsPerAgent` from 3 to 10 in `internal/monitor/jobs.go` and removed `MinTargetsPerAgent` / `pickAgent` auto-packing.
- Updated `(*Jobs).Create` to take a single required `agentID string`, enforce exclusivity via `ErrAgentBusy`, enforce the 10-target cap via `ErrNoCapacity`, and assign all targets to `agentID`. Updated `(*Jobs).AddPath` to bind new path targets to the job's assigned agent with the 10-target cap.
- Updated `internal/panel/monitor.go`: `monCreateJob` requires `agent` (validated as an online, non-removed `RoleMonitor` machine), returns `ErrAgentBusy` as 409, and `/api/monitor/config` advertises `busy` and `job_id` per monitor agent.
- Updated `(*Manager).createTestMonitorJob` in `internal/fleet/project.go` to auto-select one free online monitor agent (returning `ErrNoMonitorAgent` / `ErrAgentBusy` if none available), and mapped `ErrAgentBusy` to 409 in `internal/panel/project.go`.
- Updated `web/src/pages/MonitorPage.jsx` with a required Monitor agent `<select>` (free online agents only), disabled submit until selected, added no-free-agent hint, updated one-agent-per-job copy, and rebuilt `web/assets/dist/app.js` via `./web/build.sh`.
- Updated `jobs_test.go`, `monitor_test.go`, `monitor_history_test.go`, `observe_stream_test.go`, `agentdial_test.go`, `observe_store_test.go`, `internal/agent/monitor_test.go`, `internal/fleet/project_test.go`, `internal/panel/project_test.go`, and `internal/panel/report_test.go`.
- Verified `gofmt -l .` (clean), `go vet ./...`, `go build ./...`, `./scripts/test.sh server` (all pass), and `./web/build.sh`. (`check-app` not present in repo/PATH.)

<!-- wf: commits=b7d4ffe left=- tests=server:pass blocked=no -->
