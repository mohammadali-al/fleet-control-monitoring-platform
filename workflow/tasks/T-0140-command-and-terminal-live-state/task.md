---
id: T-0140
title: command-and-terminal-live-state
state: merged
touches: [internal/exec/queue.go, internal/fleet/fleet.go, internal/panel/api.go, internal/panel/ws.go, web/src/pages/CommandsPage.jsx, web/src/pages/TerminalPage.jsx, web/assets/dist/app.js]
tests: [server]
after: [T-0139]
shares: {}
model: {codex: "gpt-6.1-sol high"}
---

## Why

Command and PTY lifecycle messages trigger repeated list downloads. Newly queued commands also start individual output GETs whose responses can overwrite newer chunks.

## What to build

### Backend

- Register `commands.list` with scopes matching the existing one-shot history and active PTY list, plus `commands.output` for one-shot output. Use authoritative command rows by session, with mode, user, shot, state, queue position, exit/refusal and timestamps. Apply lifecycle commits and emit changes for neighboring queue positions, rows leaving active PTY membership and retained history eviction. Bound scopes and coalesce changed rows without losing a terminal result required by a Live Runs card.
- Sequence one-shot output at its recording owner using a monotonic byte/record cursor and explicit stream boundaries. Bootstrap and catch up from a bounded consistent snapshot or retained replay. For newly discovered sessions, seed output from retained replay on the shared socket when possible and batch the cursors for snapshot and safety checks across visible sessions, subject to a bounded request size and recovery concurrency. Avoid a separate detail GET for every queued frame or visible card. Keep outstanding bytes and per-session and overall retention bounded. Preserve stdout/stderr order and raw UTF-8 bytes through reassembly. Indicate truncation and unavailable ranges explicitly. Preserve current live tail visibility and legacy captured-output GET semantics.
- Reuse the Bus and T-0133 recovery protocol. Authorize the new scopes as the existing operator API does. Keep legacy lifecycle and chunk frames valid for legacy consumers. Keep interactive shell I/O, ownership and replay on `/ws/shell`.

### Frontend

- Use the shared command list for Commands history and the active PTY list in Terminal. Reuse T-0138's `useMachines` adapter for machine selectors. Remove the 120/200 ms command-related GET debounces, the 150 ms PTY session debounce and direct list reads caused by shell session/state frames and tab removal on the supported path. Remove duplicate machine refreshes on hello. Successful mutations use their results or topic-targeted reconciliation without a separate lifecycle-driven GET.
- Subscribe to bounded output for runs displayed in Commands and reconcile using per-session cursors. Use the same retained records for initial display and recovery, preserving ordering across a racing snapshot, append and exit. Keep finished cards until the existing submit flow sweeps them, and release their output demand when swept. Preserve shot grouping, queue position, cancel behavior, Terminal attach/reattach and dangerous-command confirmations. Select the sole legacy adapter for unsupported topics.

## Out of scope

Interactive PTY wire I/O, command authorization, command execution semantics and history persistence redesign.

## Done means

- Verify a multi-host command burst, position changes, refusal/exit races, PTY open/reattach/cancel, split UTF-8, concurrent output, truncation, replay and reconnect. Finished card behavior, shot grouping, and legacy clients and servers still work.
- Retained output recovers without duplicates or missing bytes, with an explicit indication when history is unavailable. Lifecycle frames and shell-local events produce no state-refresh GET burst. Opening a burst of new commands produces bounded output bootstrap and recovery work.

## Facts this brief relies on

- `web/src/pages/CommandsPage.jsx:340–355` fetches output and one-shot history. `web/src/pages/CommandsPage.jsx:420–434` debounces history and machine requests. `web/src/pages/CommandsPage.jsx:474–495` loads output on a previously unknown queued frame, and `web/src/pages/CommandsPage.jsx:525–532` refreshes lists after lifecycle frames and hello.
- `web/src/pages/TerminalPage.jsx:161–188` invokes the session-change callback on shell session/state frames. `web/src/pages/TerminalPage.jsx:447–482` loads and debounces the active PTY list and requests machine recovery on hello.
- `internal/exec/queue.go:316–334` records completion before emitting exit. `internal/exec/queue.go:490–506` returns the ordered queue snapshot used for position calculation.

## Notes for the doer

Run `scripts/test.sh server` and `npm --prefix web run build`. Verify and commit regenerated `web/assets/dist/app.js` with the task changes. Use an isolated command and PTY fixture and record output recovery and network checks in the task log.
