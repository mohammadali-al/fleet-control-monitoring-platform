---
id: T-0129
title: Negotiate v2 update commands, reports, and reconciliation
state: draft
touches: [internal/channel/envelope.go, internal/channel/binary.go, internal/channel/agent.go, internal/channel/agentdial.go, internal/channel/server.go, internal/fleet/fleet.go, internal/fleet/update.go, internal/agent/update.go, internal/agent/version.go, internal/agent/worker.go, internal/agent/monitor.go, internal/agent/agentdial.go, internal/enroll/server.go, internal/panel/machines.go]
tests: [server, agent]
after: [T-0128]
shares: {}
model: {codex: "gpt-6.1-sol high"}
---

## Why

One lost result can strand the panel, and a delayed report can change the wrong operation. Both sides need reliable replay and fresh evidence of running identity.

## What to build

### Backend

Add optional update capabilities to the existing authenticated handshake. Keep the existing paths, identity checks, evidence negotiation, and v1 envelopes. Use distinct v2 message names only after both peers advertise support and bind capabilities to the authenticated session. Keep all ordinary traffic working across both mixed-version pairings. A new agent may accept a v1 install only with matching trusted release metadata and working local recovery. Report v1 results in the legacy format. An unresolved v2 journal must finish or recover locally before another install can begin.

Implement start, accepted, status, status query, status acknowledgment, cancel, and a trial grant with scoped health confirmation. Bind commands and results to machine, request ID, generation, and digest. Persist acceptance before replying, replay the same result for a duplicate start, and keep a durable terminal outbox until the server acknowledges its own committed result. Fence cancellable work, stop and join its worker, and serialize cancellation with the supervisor's activation intent. If activation wins, finish commit or rollback and report the actual outcome. Confirm health with a fresh authenticated application exchange tied to the new launch and verified executable identity.

Prefer authenticated HTTPS by digest and retain bounded, negotiated channel fallback. Allow fallback on a supported connectivity failure and preserve the original pin. Never treat an integrity failure as permission to use a different object. A retry can restart private staging safely. Verify exact size, full SHA-256, version, OS, and architecture before staging for the T-0128 supervisor.

Report periodic contact and actual byte or phase progress separately. Retry idle transfers under bounded budgets. Upon contact loss, display an unknown outcome and query the durable journal on reconnect. Record progress by sequence and reconcile against a fresh authenticated running identity. A timeout or version string alone cannot confirm success or allow a new generation.

### Frontend

None. Provide additive state and action eligibility to the existing API for the later UI brief.

## Out of scope

Automatic campaign admission, partial transfer resume, and new binary frame encoding for the fallback.

## Done means

- Old server with new agent and new server with old agent preserve ordinary operation in both connection modes. Neither side sends unsupported v2 frames.
- Duplicate starts, reordered results, dropped terminal acknowledgments, controller restart, and conflicting cancel and activation converge without double install or lost outcome.
- A healthy slow transfer can advance beyond five minutes. Missing contact, stalled transfer, and a verified terminal failure remain distinct.
- A same-version rebuild with a different digest remains eligible. The old process or a stale connection cannot provide a successful trial proof.

## Facts this brief relies on

- `internal/channel/envelope.go:404` defines the current hello payload.
- `internal/channel/binary.go:93` handles recording existing evidence capability negotiation.
- `internal/channel/envelope.go:498` defines the legacy update command type.
- `internal/agent/update.go:712` sends the current result once.
- `internal/fleet/update.go:149` marks a swept update failed.
- `internal/agent/version.go:31` begins a version and platform payload without an executable digest.

## Notes for the doer

Reuse T-0127 scheduling and T-0128 local recovery. Persist the grant before issuing it. A trial whose grant delivery is uncertain stays reserved until the agent proves its state. Keep terminal reporting outside the installation critical section.
