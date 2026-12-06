## 2026-12-06 — T-0120 implementation

- Ran `./scripts/wf start T-0120` successfully; branch `task/T-0120` was created and hooks wired. Read the brief and enforced rules, and verified the cited code facts before editing; no mismatch or hook refusal occurred.
- `internal/fleet/bus.go`: added `EventMachineRemoved` for permanent registry deletion.
- `internal/fleet/fleet.go`: exported `Manager.PublishMachine`, emitted a tombstone after Delete's persistence attempt, published queue snapshots only on queued/running/exited, and published watchdog snapshots only when ApplyWatchdogEvent ran.
- `internal/panel/ws.go`: forwarded tombstones as exactly `{"type":"machine_removed","on":"<id>"}` and documented the removal use of On.
- `internal/enroll/enroll.go`: added the nil-safe Publish callback; enrollment publishes after successful persistence/reconcile, stop/start publish retained mutations despite persistence errors, and detach publishes its removed:true snapshot after reconcile even on persistence failure. All new callback invocations run after releasing the enrollment lock.
- `cmd/fleet-server/enroll.go`: added PublishMachine to enrollHost and wired the Publish callback. `cmd/fleet-server/enroll_test.go`: taught fakeHost to record published ids.
- `internal/panel/api.go`: added Backend.PublishMachine and called it after successful watchdog-group persistence.
- Added `internal/fleet/machine_push_test.go` for the queue lifecycle counts, chunk/refused exclusion, watchdog change/deduplication (including the persisted LastEvent guard), and permanent-delete tombstones. The queue fixture sends synthetic envelopes and launches no agent or command process.
- Added `internal/fleet/enroll_push_test.go` for real machine bus events on token enrollment/stop/start/detach, retained stop/start/detach mutations after save failures, and no publish for rolled-back enrollment.
- Added `internal/panel/machine_push_test.go` for actual /ws/events tombstone and group-update frames, plus `cmd/fleet-server/enroll_push_test.go` for production callback wiring through the runner fallback. None of the new tests spawns a PTY.
- Self-check: `go build ./...` exited 0 with no output.
- Self-check: `go test ./cmd/fleet-server/... ./internal/... -skip 'TestCommandShotID|TestMonitorLiveOmitsPTYShells|TestShell|Terminal|PTY|Pty' -count=1` exited 0; every tested package reported `ok`, including fleet (7.797s), panel (7.069s), enroll (2.888s), and fleet-server (0.417s). The focused new-test run also passed. `git diff --check` passed.
- Did not run `./scripts/test.sh server`: the operator explicitly requires the PTY-skipping command in this environment; the supervisor/CI retains the full-suite gate. Backend only, so no web rebuild or check-app was needed. No web files, task state, fetches, timers, or other excluded paths changed. No background processes or fixture directories remain; no merge or push performed.

wf: {task: T-0120, branch: task/T-0120, build: pass, tests: [server-pty-skipped], full-server: supervisor-ci, check-app: n/a, left: []}
