---
id: T-0142
title: fix-executor-shutdown-inflight-session-race
state: merged
touches: [internal/exec/executor.go, internal/fleet/fleettest/loopback.go, internal/exec/executor_test.go]
tests: [server]
after: []
shares: {}
model: {codex: "gpt-6.1-sol high"}
---

## Why

The server test suite intermittently hangs (~5–10% of full `internal/panel` runs) on
`TestCommandShotID` until the 10-minute package timeout. It is a pre-existing race in `internal/exec`,
exposed by the in-process `fleettest` loopback — not a defect in any one test, and unrelated to the
live-state redesign (the identical hang reproduces on a clean tree with that work stashed).

The race: `Executor.Handle` (channel.TypeRun) calls `e.wg.Add(1)` and then launches a goroutine that
runs `e.run(p)`. `run` only inserts the session into `e.sessions` *after* validation, at
`executor.go:261` under `e.mu`. `Executor.Shutdown` locks `e.mu`, calls `requestStop` on every session
currently in `e.sessions`, unlocks, then `e.wg.Wait()`. If `Shutdown` runs in the window *after*
`wg.Add(1)` but *before* `run` registers the session, that session is never told to stop: its PTY
shell keeps running, `run` never returns, its `wg.Done` is never called, and `wg.Wait()` blocks
forever (the captured goroutine dump shows `Manager.Close` → `Executor.Shutdown` → `wg.Wait`, with the
session stuck in `Executor.wait`/`runPTY` on a live `/bin/sh`).

The `fleettest` loopback makes this reachable: `link.Run` calls `k.ex.Shutdown()` on ctx-cancel while
`link.Send` can still call `k.ex.Handle(...)` concurrently. `-race` additionally flags `wg.Add`
(in `Handle`) racing `wg.Wait` (in `Shutdown`) — itself a `sync.WaitGroup` misuse (a positive-delta
`Add` that begins when the counter is zero must happen-before a `Wait`).

## What to build

### Backend — `internal/exec/executor.go`

- Add a `shutdown bool` field to the `Executor` struct, guarded by the existing `e.mu`.
- In `Shutdown`, set `e.shutdown = true` inside the existing `e.mu` critical section (together with /
  before the `requestStop` loop), so the flag is published under the same lock `run` and `Handle` use.
- Close the registration window in `run`: after assigning `e.sessions[p.SessionID] = a` (executor.go:261)
  and while still holding `e.mu`, read the shutdown flag; after unlocking, if it was set, immediately
  `a.requestStop(ReasonTerminated)`. This guarantees a session that registered *after* Shutdown's loop
  is still terminated. (`requestStop` is idempotent via `stopOnce`, so double-stop is safe.)
- Prevent the `wg.Add`-vs-`wg.Wait` race in BOTH `Handle` (channel.TypeRun) and `RunSync` using this
  exact admission sequence: `e.mu.Lock()` → check `e.shutdown` → if set, `e.mu.Unlock()` and return
  without adding or running → otherwise `e.wg.Add(1)` → `e.mu.Unlock()`. The `Add` MUST happen under
  `e.mu` in the same critical section as the shutdown check. Only THEN launch the goroutine in
  `Handle`, or call `e.run(p)` synchronously in `RunSync`, outside the lock. Preserve the matching
  deferred `e.wg.Done()` for each admitted run; never hold `e.mu` through execution or `wg.Wait()`.
- Net effect: `e.mu` is the single serialization point. A run either (a) registers before Shutdown's
  loop and is stopped by it, (b) observes `shutdown` at registration and stops itself, or (c) is never
  `Add`ed because `Handle`/`RunSync` saw `shutdown` first. No in-flight run can outlive `wg.Wait()`.

### Test support — `internal/fleet/fleettest/loopback.go`

- Add a shutting-down flag guarded by the existing `k.mu`, separate from `up`. On ctx cancellation,
  `link.Run` must lock `k.mu`, set the flag, unlock, and only then call `k.ex.Shutdown()`.
- `link.Send` must decide admission under `k.mu`: reject with `channel.ErrNotConnected` if shutting
  down or offline, otherwise admit the call. Check the guarded fields directly rather than calling
  `Online()` while holding `k.mu`. RELEASE `k.mu` BEFORE calling `k.ex.Handle(ctx, env)`.
- Never hold `k.mu` across `Handle` or `Shutdown`: the PTY input-refusal path sends back synchronously
  (`internal/exec/pty.go:89`), and `agentSide.Send` re-acquires `k.mu`
  (`internal/fleet/fleettest/loopback.go:111`); session output/exit delivery also needs this mutex.
  An already-admitted `Handle` may overlap `Shutdown`; rely on the corrected executor admission and
  late-registration guards to make that safe. Calls admitted after the flag is set must be rejected.
- Preserve existing `SetOnline`/`Online` behavior for the normal (non-shutdown) path. `SetOnline(true)`
  must not clear the shutting-down flag or permit further delivery after shutdown begins.
- Add focused loopback tests (new test files are free) for (a) shutdown rejection, including after
  `SetOnline(true)`, and (b) a PTY input refusal whose synchronous callback completes without the
  callback-reentrancy deadlock. Bound each test's wait and clean up its sessions and goroutines.

### Regression test — `internal/exec/executor_test.go` (new test func; new files are also free)

- Force the Add-before-Shutdown-before-register ordering with a test-controlled synchronization point;
  a minimal unexported test seam in `executor.go` is permitted if needed, with no public API change
  and no effect when unused. Configure any seam before starting concurrent work. Pause an admitted
  run AFTER `wg.Add(1)` and releasing `e.mu`, but BEFORE session registration. While it is paused,
  start `Shutdown` and synchronize with completion of its shutdown-flag/session-scan critical section
  (for example, a test seam after it releases `e.mu` and before `wg.Wait()`), then release the run to
  register. Keep the synchronization usable with the pre-fix lifecycle; do not pause while holding
  `e.mu`.
- Use a command that stays alive without termination, such as a PTY shell with no execution timeout,
  so a missed stop cannot pass merely because the command exits naturally. Assert that `Shutdown`
  completes within an explicit short test timeout, well below the suite timeout. With the same test
  seam retained, reverting the lifecycle fix must reliably fail this assertion (or trip `-race`).
  Failure cleanup must release synchronization points, terminate any surviving session/process, and
  join started goroutines so neither the pre-fix failure nor test cleanup waits indefinitely.
- Exercise the forced ordering through BOTH entry points, `Handle` (channel.TypeRun) and `RunSync`.
  Also test both entry points after shutdown has begun: they must return without execution or a
  `wg.Add`. Use synchronization to establish the ordering; iteration count, immediate concurrent
  calls, and fixed `time.Sleep` are not substitutes for the synchronization point.

## Out of scope

- Any behavior change to command execution, PTY/one-shot/replica logic, input/resize/terminate
  handling, or the executor's public API shape beyond adding the internal flag.
- Reworking the WaitGroup/session lifecycle beyond closing this race.
- Any production (non-test) channel transport — only the `fleettest` loopback changes here.
- No frontend changes; no `web/assets/dist/app.js` rebuild.

## Done means

- `Executor.Shutdown` can no longer block forever on a run that was in flight (`Add`ed but not yet
  registered) when `Shutdown` ran; such a run is terminated and `wg.Wait()` returns.
- No `-race` finding between `Handle`/`RunSync` and `Shutdown` (no `wg.Add` concurrent with `wg.Wait`
  on a zero counter; already-admitted loopback calls overlapping shutdown are safe under the executor
  guards, and later calls are rejected).
- The deterministic regression tests force Add-before-Shutdown-before-register through BOTH `Handle`
  and `RunSync`, using a command that stays alive without termination. With the test seam retained,
  the pre-fix lifecycle fails within a bounded timeout (or trips `-race`); the fixed lifecycle passes
  promptly. Both entry-point guards also reject runs after shutdown begins. All failure paths clean
  up sessions/processes and goroutines without hanging.
- Focused loopback tests verify shutdown rejection (including after `SetOnline(true)`) and completion
  of a PTY input-refusal callback without deadlock. Neither `Handle` nor `Shutdown` runs under `k.mu`.
- `TestCommandShotID` and the full `internal/panel` package pass repeatedly — run the package several
  times, including `-race` — with no hang.
- `scripts/test.sh server` passes; `go test -race ./internal/exec/... ./internal/fleet/... ./internal/panel/...`
  passes.

## Facts this brief relies on

- `internal/exec/executor.go:73-82` — `Executor` struct has `mu sync.Mutex`, `sessions map[string]*active`,
  `wg sync.WaitGroup`; there is **no** `shutdown` field yet. `shutdown` occurs in the regex string
  literal in `gate.go:52` and in `internal/exec/gate_test.go:33` ("shutdown -h now"); neither occurrence
  collides with a struct field, so adding `Executor.shutdown` remains safe.
- `executor.go:134-142` — `Shutdown` locks `e.mu`, loops `e.sessions` calling
  `a.requestStop(ReasonTerminated)`, unlocks, then `e.wg.Wait()`, then `e.stop()`.
- `executor.go:190-194` — `Handle` channel.TypeRun does `e.wg.Add(1)` then
  `go func(){ defer e.wg.Done(); e.run(p) }()`.
- `executor.go:171-175` — `RunSync` does `e.wg.Add(1); defer e.wg.Done(); e.run(p)`.
- `executor.go:255-262` — `run` locks `e.mu`, dup-checks, assigns `e.sessions[p.SessionID] = a` at
  `:261`, unlocks at `:262` (then a deferred cleanup deletes the session on return).
- `executor.go:487` — `func (a *active) requestStop(reason string)` is idempotent via `a.stopOnce`.
- `internal/fleet/fleettest/loopback.go:94-100` — `link.Send` returns `channel.ErrNotConnected` when
  `!k.Online()`, otherwise calls `k.ex.Handle(ctx, env)`.
- `loopback.go:102-106` — `link.Run` waits `<-ctx.Done()` then calls `k.ex.Shutdown()`.
- `loopback.go:79-85` — `link` has `mu sync.Mutex` guarding `up` and serialising delivery to `h`.

## Notes for the doer

- Keep the change minimal and inside `touches`. Do not alter the `active`/`Session` structs beyond
  what the fix needs (the lifecycle fix should need only the one `Executor.shutdown` field; a minimal
  unexported test seam is permitted as described above).
- `requestStop` is safe to call more than once (stopOnce), including on a session already stopped by
  Shutdown's loop.
- Make the regression tests deterministic using the synchronization ordering above for both entry
  points, with bounded failure and cleanup; do not rely on iteration count or sleeps to hit the window.
- Verify the flake is gone by running `internal/panel` several times and under `-race`. Record the
  commands and results in `log.md`.
