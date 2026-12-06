---
id: T-0130
title: Schedule automatic updates only for verified idle agents
state: draft
touches: [cmd/fleet-server/main.go, internal/config/config.go, internal/channel/envelope.go, internal/fleet/open.go, internal/fleet/fleet.go, internal/fleet/update.go, internal/fleet/reboot.go, internal/fleet/maneuver.go, internal/exec/queue.go, internal/agent/worker.go, internal/agent/maneuver.go, internal/agent/update.go, internal/agent/servicecontrol.go, internal/agent/monitor.go, internal/agent/agentdial.go, internal/probe/probe.go]
tests: [server, agent]
after: [T-0129]
shares: {}
model: {codex: "gpt-6.1-sol high"}
---

## Why

A controller release should start updating eligible idle agents even when no connection is replaced. A stale empty queue snapshot cannot establish that an agent is safe to restart.

## What to build

### Backend

On durable release activation, evaluate the stable runtime's already-connected sessions against T-0126's pinned platform targets. Ask for fresh capability, running identity, and readiness. Reevaluate after authenticated handshake, idle transitions, and a bounded recovery scan. Save a single automatic operation per machine and target digest through the existing scheduler. Persist source, policy decisions, and defer reason. A matching version with a different digest can qualify. Keep stock agents fully operable and mark them manual or managed-upgrade only.

Require cohort opt-in and support windows, limits, a durable pause, and a cohort failure threshold. Jitter reconnect reevaluations and retries. Honor the existing transfer cap and one trial per configured failure domain by default. Per-machine cancel suppresses automatic requeue of that digest until explicit resume or a new target. Campaign pause blocks new admission and pauses pre-activation work. Issued trials reconcile before new grants. Keep production auto dispatch disabled until T-0132 qualifies T-0131's panel.

Treat pending and running commands, shells, staged and active maneuvers, and service, reboot, reprovision, or recovery work as incompatible with automatic update admission. Check both server-side and agent-local state. Unknown readiness defers. Recheck at acquisition and activation using the same guards as work admission. If new work arrives before the trial reservation, invalidate acquisition permission, stop or pause transfer and verification, release capacity, and admit the work. Once a trial is reserved, hold new work through a confirmed commit or rollback. Bind the trial grant to the operation, authenticated session, and idle revision. For monitors, wait for an in-flight probe to finish at the trial boundary and hold new probes during the short trial.

### Frontend

None. Expose automatic source, phase, defer reason, and action eligibility to the machine projection for T-0131.

## Out of scope

Automatic migration of incumbent socket ownership, automatic installation on stock agents, and blanket enablement.

## Done means

- A release switch queues a capable idle agent on the same live connection. A busy agent enters after its work completes. An agent with unknown readiness stays deferred.
- Commands, shells, maneuvers, and service actions racing admission do not overlap an automatic trial. A monitor does not lose in-flight probe work to activation.
- A reconnect storm and controller restarts create no duplicate automatic operation and respect global and failure-domain limits.
- Policy pause, cancellation, and its suppression survive restart. One failure domain can advance while another awaits trial recovery.

## Facts this brief relies on

- `internal/exec/queue.go:119` states that interactive shells live outside the one-shot FIFO.
- `internal/exec/queue.go:500` includes shells in the queue snapshot.
- `internal/agent/worker.go:259` documents that a run can arrive before configuration and wait for it.
- `internal/agent/maneuver.go:44` and `internal/agent/maneuver.go:45` store staged and active maneuvers separately.
- `internal/fleet/fleet.go:1962` exposes a separate service-control entry point for agents.

## Notes for the doer

Reuse T-0129's operation, grant, and readiness exchange. Tie the idle check to the admission boundary. Cover an in-flight command awaiting configuration as well as a genuinely empty queue.
