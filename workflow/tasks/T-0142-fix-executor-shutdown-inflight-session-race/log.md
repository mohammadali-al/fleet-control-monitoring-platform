
## 2026-12-07 — implementation and sandbox-limited verification

Implemented the brief in the three declared source/test files, plus the new
`internal/fleet/fleettest/loopback_test.go`:

- Executor shutdown flag under `e.mu`; both Handle and RunSync perform the exact
  Lock/check/Add/Unlock admission sequence; a late-registered session snapshots the
  flag while locked and requests termination after unlocking.
- Two unexported, immutable-before-use synchronization callbacks: before run
  registration (after admission/unlock), and after Shutdown's scan/unlock.
- Deterministic real, unlimited-timeout `/bin/sh` PTY tests force admission,
  shutdown scan, then registration through both entry points. Failure cleanup
  releases the pause, explicitly stops any surviving session, and joins both
  entry-point and shutdown goroutines with bounded waits. Separate tests check
  rejection during and after shutdown, including zero-counter admission.
- Loopback permanently records shutdown under `k.mu`, checks admission under that
  mutex, and releases it before Handle/Shutdown. Focused tests cover offline/
  reconnect behavior, shutdown rejection even after SetOnline(true), synchronous
  PTY refusal callback reentrancy, and session exit delivery during shutdown.

Verification commands and exact outcomes:

1. `go test ./internal/exec/ -run 'TestExecutor(ShutdownBeforeRegistration|RejectsRunsAfterShutdownBegins)$' -count=1 -v`
   — exit 1 during setup: default Go build cache is read-only. Subsequent Go
   commands used `GOCACHE=/tmp/codex-T0142-go-cache` (no source/config changes).
2. `GOCACHE=/tmp/codex-T0142-go-cache go test ./internal/exec/ -run 'TestExecutor(ShutdownBeforeRegistration|RejectsRunsAfterShutdownBegins)$' -count=1 -v`
   — PASS, exit 0; both Handle and RunSync subtests in both tests passed (0.008s).
3. `GOCACHE=/tmp/codex-T0142-go-cache go test -race ./internal/exec/ ./internal/fleet/fleettest/ -run 'TestExecutor|TestLoopback' -count=1 -v`
   — PASS, exit 0; exec 1.020s, fleettest 1.027s, no race reports.
4. Negative control: temporarily restored `HEAD:internal/exec/executor.go`, adding
   only the same two synchronization seams, and ran
   `GOCACHE=/tmp/codex-T0142-go-cache go test -race ./internal/exec/ -run '^TestExecutorShutdownBeforeRegistration$' -count=1 -timeout=30s -v`.
   — EXPECTED FAIL, exit 1: Handle failed at 3.01s and RunSync at 3.00s with
   `timed out waiting for Shutdown to stop a late-registered PTY shell`.
   Package finished in 6.024s without cleanup failures or race reports. A Python
   try/finally restored the fixed executor immediately afterward, before all
   subsequent checks. This proves the test detects the original lifecycle.
5. `GOCACHE=/tmp/codex-T0142-go-cache go vet ./...`
   — PASS, exit 0, no diagnostics.
6. `GOCACHE=/tmp/codex-T0142-go-cache scripts/test.sh server`
   — FAIL, exit 1: sandbox forbids local socket creation/listening
   (`socket: operation not permitted`), including fleet-server, channel, fleet,
   panel and other socket-dependent packages; capture also reported
   `setRecvTimeout: operation not permitted`. These are environment failures;
   the full server gate is NOT verified passing.
7. `GOCACHE=/tmp/codex-T0142-go-cache go test -race ./internal/exec/... ./internal/fleet/... ./internal/panel/...`
   — FAIL, exit 1: exec TestOverRealChannel, fleet real-channel tests and panel
   httptest setup cannot create local sockets (`operation not permitted`).
   fleettest passed (1.250s). No data-race report was emitted.
8. `GOCACHE=/tmp/codex-T0142-go-cache go test -count=5 ./internal/panel/`
   — FAIL, exit 1 (0.073s): first iteration panics in TestMachinesAPIReflectsRegistry
   at httptest.NewServer because local socket listening is forbidden. Five
   iterations did NOT complete; repeated panel success is NOT verified.
9. `GOCACHE=/tmp/codex-T0142-go-cache go test -race -count=1 ./internal/panel/`
   — FAIL, exit 1 (0.084s): same forbidden local socket at httptest setup.
10. `GOCACHE=/tmp/codex-T0142-go-cache scripts/build.sh`
    — PASS, exit 0: built bin/fleet-server, bin/fleet-agent and agents for
    linux/amd64, linux/arm64, darwin/amd64, darwin/arm64. Go emitted nonfatal
    read-only module stat-cache warnings; every target built successfully.
    No frontend source or bundle was changed/rebuilt.
11. `GOCACHE=/tmp/codex-T0142-go-cache go test -race ./internal/exec/... -skip '^TestOverRealChannel$' -count=1`
    — PASS, exit 0 (10.743s), no race reports. This covers the full executor
    package except its one socket-dependent test, including all new tests.
12. `GOCACHE=/tmp/codex-T0142-go-cache go test -race ./internal/fleet/ ./internal/fleet/fleettest/ -run '^Test(MachineStates|MachineEventsOnBus|SubmitStreamsAndExits|SerialQueue|SubmitRefusals|DangerousCommandNeedsConfirmation|AgentRefusesWithoutToken|CancelQueuedAndRunning|ConnectionLossEndsRunningCommand|ShellRoundTrip|ShellScrollbackRingBufferBounded|CommandHistoryPersistenceAndReload|Loopback.*)$' -count=1`
    — PASS, exit 0: fleet 1.752s, fleettest 1.034s, no race reports. This validates
    the changed loopback with real executor sessions and fleet lifecycle tests.
13. `GOCACHE=/tmp/codex-T0142-go-cache go test ./internal/panel/ -run '^TestCommandShotID$' -count=5`
    — FAIL, exit 1 (0.015s): TestCommandShotID's first setup panics at the forbidden
    httptest socket. Its repeated runtime behavior remains unverified here.
14. `git diff --check` — PASS, exit 0.

Workflow / delivery limitations:

- `scripts/wf start T-0142` succeeded, creating/checking out `task/T-0142` and
  wiring the hooks. The brief's premise matched the code; no hook refused work.
- `git branch -m doer/T-0142` failed with read-only filesystem while moving its
  reflog. `git checkout -b doer/T-0142` failed because the sandbox cannot create
  `.git/refs/heads/doer/T-0142`. Current branch remains `task/T-0142`.
- Requested external correction of branch-metadata access (or authorization for
  the workflow-created branch) while continuing implementation and checks.
- Required full test gates and requested branch/commit delivery remain blocked
  by sandbox permissions, not marked complete. No push was performed.
- All test/build subprocesses completed. The temporary Go cache is the only
  task-specific temporary directory retained for subsequent verification.

<!-- wf: commits=none left=/tmp/codex-T0142-go-cache tests=vet:pass,build:pass,executor-race:pass,loopback-race:pass,server:blocked,race-suite:blocked,panel-repeat:blocked,panel-race:blocked blocked=yes -->

## 2026-12-07 — staging also blocked by read-only Git metadata

`git add internal/exec/executor.go internal/exec/executor_test.go internal/fleet/fleettest/loopback.go internal/fleet/fleettest/loopback_test.go workflow/tasks/T-0142-fix-executor-shutdown-inflight-session-race/log.md`
failed (exit 128): `Unable to create .../.git/index.lock: Read-only file system`.
No commit can be created under these filesystem permissions, even on the
workflow-created branch. No hook ran or refused; no permission bypass was
attempted. All implementation and test/log changes remain in the working tree.
The requested author and Co-Authored-By trailer cannot be applied until Git
metadata is writable. No commit and no push were made.

<!-- wf: commits=none left=/tmp/codex-T0142-go-cache tests=vet:pass,build:pass,executor-race:pass,loopback-race:pass,server:blocked,race-suite:blocked,panel-repeat:blocked,panel-race:blocked blocked=yes -->
