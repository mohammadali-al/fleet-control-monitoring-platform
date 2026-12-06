# T-0119 log

## Doer entry
Added `if c.Mode == "pty" { continue }` in the monitor live command loop (`internal/panel/monitor.go`), before the Started/Finished guard. Chose the literal `"pty"` (consistent with the Commands API filter) over `exec.ModePTY` to avoid a new import. New test `TestMonitorLiveOmitsPTYShells` (`internal/panel/monitor_pty_test.go`): runs a one-shot, then opens a PTY shell on w1 and asserts the overlay keeps the one-shot and omits the shell; confirmed it fails without the fix. Note: the one-shot is run before the shell opens because the agent runs one session at a time. `go build ./...` ok; `scripts/test.sh server` all pass.

<!-- wf: commits=934367c left=- tests=server:pass blocked=no -->
