---
id: T-0119
title: monitor-overlay-hide-interactive-shells
state: merged            # draft | ready | running | blocked | review | changes | merged | closed
touches: [internal/panel/monitor.go]
tests: [server]
after: []
shares: {}
model: {claude: "sonnet high"}
operator_check: "In Monitor > Live, an open or idle interactive terminal (a PTY shell) no longer shows up as a never-ending 'running' bar in the command overlay — only actual commands (one-shots) appear there. The Commands page still lists shells as before."
---

## Why
The Monitor live command overlay surfaces **every** session an agent ran, interactive PTY shells
included: the snapshot's command loop has no mode filter (`internal/panel/monitor.go:239-251`). An
open — or recently open — terminal has no end time (`End = c.Finished`, nil until the shell is closed
or reaped), so it renders as a perpetual **"running"** bar with no command text. That is the "nothing
is running but there is something there" the operator saw.

This is NOT a disconnect/timeout gap (the earlier guess was wrong — verified in code):
- A dropped link is detected by the keepalive ping (20 s interval, 10 s missed-pong timeout,
  `internal/channel/server.go:21-22,205-216`); on the resulting offline transition the manager calls
  `exec.Queue.ConnectionLost` (`internal/fleet/fleet.go:889-890`), which marks the in-flight one-shot
  **and** all running shells as `ReasonLost` (`internal/exec/queue.go:401-415`).
- A one-shot on a still-connected agent is bounded by `DefaultTimeout` (300 s,
  `internal/exec/queue.go:291-294`).
- A detached interactive shell is reaped after `ShellIdleTimeout` (default 15 min,
  `internal/fleet/fleet.go:253,1438-1452`).

So the only genuinely *perpetual* "running" entry is an interactive shell — and it only looks wrong
because the **monitor overlay** shows it. The monitor command overlay is meant to annotate the probe
timeline with **commands**, not interactive terminals, so it should simply exclude PTY shells.

## What to build
**Backend only.** In the monitor live snapshot's command loop (`internal/panel/monitor.go:239-251`),
skip interactive shells before appending to `cmds`:

```go
if c.Mode == "pty" { // interactive terminal, not a command shot — keep it out of the overlay
    continue
}
```

`"pty"` is `exec.ModePTY` (`internal/exec/messages.go:14`) and matches the literal mode values the
Commands API already filters on (`internal/panel/api.go:439,445`). If you prefer a named constant,
add the `internal/exec` import and use `exec.ModePTY`; otherwise the literal is consistent with
existing code — document the choice in `log.md`. Everything else (the `Started`/`Finished` guard,
`since` filter, shot id, packet-stat population, intervals) stays exactly as is.

## Out of scope
- The exec queue lifecycle, `ConnectionLost`, the shell reaper, `ShellIdleTimeout`, and the one-shot
  `DefaultTimeout` — they already resolve sessions; **do not touch them**.
- The Commands page / `GET /api/commands` (`internal/panel/api.go`) — it must still list shells (its
  `?mode=` filter is unchanged).
- The frontend overlay (T-0116) — no change; once `pty` entries are absent from `commands[]`, the
  overlay simply won't draw them.
- Any change to how shells are shown elsewhere (terminal page, history).

## Done means
- `GET /api/monitor/live` `commands[]` excludes `mode == "pty"` entries; one-shot commands are
  unchanged (still grouped by shot, with packet stats).
- A new server test asserts a running PTY shell is omitted from the monitor live `commands` while a
  concurrent one-shot is present (fixtures only, no real data).
- `go build ./...` reproducible; `scripts/test.sh server` passes. Backend-only; no bundle rebuild.

## Facts this brief relies on
- Overlay command loop with NO mode filter: `internal/panel/monitor.go:239-251` — `for _, c := range
  s.be.Commands()`, skips not-yet-started (`c.Started == nil`) and finished-before-`since`, then
  appends `monCommand{... Mode: c.Mode, Shot: c.Shot, Start: start, End: c.Finished}`; `End` is nil
  while running.
- `Command.Mode` carries the exec mode string: set in `commandFromEntry` from `e.Mode`
  (`internal/fleet/fleet.go:1578-1582`); mode values `exec.ModeOneShot = "oneshot"` /
  `exec.ModePTY = "pty"` (`internal/exec/messages.go:13-14`).
- Disconnect already resolves running sessions: `exec.Queue.ConnectionLost`
  (`internal/exec/queue.go:401-415`) finishes `q.current` + running `q.shells` as `ReasonLost`;
  called on link-offline at `internal/fleet/fleet.go:889-890`; offline detected via the keepalive
  ping (`internal/channel/server.go:21-22`, `205-216`).
- PTY shells have no execute deadline (`internal/exec/queue.go:291`); reaped after `ShellIdleTimeout`
  (default 15 min, `internal/fleet/fleet.go:253`, reaper `1438-1452`).
- Existing literal mode filter in the Commands API: `internal/panel/api.go:439` (comment "oneshot or
  pty filters"), `:445` (`if mode != "" && c.Mode != mode`).

## Notes for the doer
- Read `AGENTS.md` and `workflow/rules/enforced.md` first. Backend-only; stay within `touches`
  (`internal/panel/monitor.go`; new test files are free). Stop on hook refusal; if a fact doesn't
  match the code, STOP and report.
- **Implement directly — not two-phase.** One guard clause plus a test.
- Append a `log.md` entry ending in the `wf:` footer; commit inside `touches`. Supervisor owns review,
  state, and the whole-suite trial merge.
