---
id: T-0095
title: agentdial-monitor-ack
state: merged           # draft | ready | running | blocked | review | changes | merged | closed
touches: [internal/agent/agentdial.go, internal/agent/agentdial_test.go]
tests: [server]
after: []
shares: {}
model: {claude: "sonnet high"}
operator_check: "A monitor agent connecting via AGENT_DIAL (the agent dials the main server) now processes the server's mon-data-ack and delivers monitor data continuously, instead of only a first burst then freezing (and eventually 'monitor stalled'). Behavior matches server_dial monitor agents. Live/History fill continuously for an agent_dial monitor agent."
---

## Why

**Confirmed field bug.** A monitor agent on the **agent_dial** path (`DialingMonitor`, the agent dials the
server) never processes delivery acks: its `handle` switch has no `case channel.TypeMonDataAck`, so the ack
falls into the default branch and is logged `ignoring envelope a monitor agent does not handle`
(`internal/agent/agentdial.go:273`). Per T-0090, the flusher keeps every batch until a **matching ack**; with
acks dropped, the agent re-sends the **first** batch forever and never sends new samples — so Live shows one
burst then freezes, and after 10 min it hits "monitor stalled". The **server_dial** path handles the ack
correctly (`internal/agent/monitor.go:322-329` → `m.fl.HandleAck(ack)`), which is why other agents stream
fine. The T-0090 ack case was added to `monitor.go` but **missed** in `agentdial.go`.

Observed: `ubuntu-server-2` (agent_dial) logged `ignoring envelope ... type=mon-data-ack` and its Live data
froze after a burst; the macbook monitor agent (other path) streamed continuously.

## What to build

- In `internal/agent/agentdial.go`, `DialingMonitor.handle`, add the **same** `case channel.TypeMonDataAck`
  that `monitor.go:322-329` has: unmarshal `channel.MonDataAckPayload`, on error `Warn("bad mon-data-ack")`
  and return, else `m.fl.HandleAck(ack)` and return. `DialingMonitor` already has the flusher `m.fl`
  (`agentdial.go:147,175`), so this is a one-case addition.
- **Verify the reconnect resend is also wired** on this path: the server_dial path calls `m.fl.Reconnected()`
  on connect (`monitor.go:294`) to re-send the oldest un-acked batch. Confirm `DialingMonitor` does the
  equivalent on (re)connect; if it is missing, add it (it's part of the same reliability contract).

## Out of scope

- The server-side ack emission, the checksum/idempotency logic, the 10-min stall, the flusher itself
  (all correct — only the agent_dial handler is missing the case).
- The worker/other envelope handling; refactoring the two handle switches into one shared dispatcher
  (nice-to-have, not this fix).

## Done means

- An agent_dial monitor agent processes mon-data-ack and delivers continuously (no burst-then-freeze); it
  re-sends correctly on reconnect.
- A test proves `DialingMonitor.handle` routes `TypeMonDataAck` to `fl.HandleAck` (and, if added, that
  reconnect triggers a resend) — mirror the existing server_dial ack test if there is one
  (`internal/agent/monitor_ack_test.go` / `reboot_test.go` style over mTLS).
- No regression to mon-config/service-control/update handling on the agent_dial path.
- `gofmt`/`go vet`/`go build`/`scripts/test.sh server` green.

## Facts this brief relies on

- Working ack case (to mirror): `internal/agent/monitor.go:322-329` (`case channel.TypeMonDataAck` →
  `m.fl.HandleAck(ack)`); reconnect resend `monitor.go:294` (`m.fl.Reconnected()`).
- Missing case (the bug): `internal/agent/agentdial.go` `DialingMonitor.handle` (~`:260-275`) — cases for
  ServiceControl/PublicIPRefresh/AgentUpdate/MonConfig, then default ignores everything else incl.
  `mon-data-ack` (`:273`).
- `DialingMonitor` has the flusher: `agentdial.go:147` (`fl *monitor.Flusher`), `:175` (`NewFlusher`),
  `:220` (`m.fl.Run`).
- Ack payload type: `channel.MonDataAckPayload`; delivery contract: T-0090.

## Notes for the doer

- Tiny, surgical fix — add the one case (and the reconnect resend if missing); do not refactor.
- This is the bug actually breaking live monitoring for agent_dial agents, so keep it focused and correct;
  add the test so it can't regress.
