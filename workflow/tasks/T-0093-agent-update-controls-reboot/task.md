---
id: T-0093
title: agent-update-controls-reboot
state: merged           # draft | ready | running | blocked | review | changes | merged | closed
touches: [internal/fleet/update.go, internal/fleet/update_test.go, internal/fleet/fleet.go,
          internal/channel/envelope.go, internal/agent/monitor.go, internal/agent/agentdial.go,
          internal/agent/agent_test.go, internal/panel/api.go, internal/panel/machines.go,
          internal/panel/machines_test.go, web/src/pages/MachinesPage.jsx,
          web/assets/dist/app.js, web/assets/dist/app.css]
tests: [server]
after: []
shares: {}
model: {claude: "sonnet high"}
operator_check: "On the Machines page: (1) a stuck/failed agent update can be CANCELED / re-initiated immediately — a Cancel/Retry control resets the update state so a new update can be pushed without waiting for the stall timeout; (2) each agent row has a Force reboot button (with a confirm dialog) that reboots the agent HOST; (3) an agent whose reported version already equals the target no longer shows a stale 'Update failed: timed out' — the update status reconciles to up-to-date once the agent reports the target version."
---

## Why

Three related agent-control gaps the operator hit:
1. **Can't re-init a stuck update.** An update stuck in `downloading` only clears when `sweepStalledUpdates`
   (`internal/fleet/update.go:111`) flips it to `failed` after `AgentUpdateStallTimeout`; there is no way to
   cancel/reset it and retry immediately.
2. **No force-reboot.** There's service-control (stop/start) but no way to reboot an agent's host from the panel.
3. **Stale `failed` status after a successful update.** Two agents both read `0.8.7`, but one still shows
   "Update failed: timed out: agent did not report update progress" (operator screenshot). `UpdateAgent`
   already compares `mc.AgentVersion == target` (`update.go:197-198`), but a stored `AgentUpdateState` left at
   `failed` by the stall sweep is never reconciled when the agent later reports the target version.

## What to build

**A. Cancel / force re-init a stuck or failed update (`internal/fleet/update.go`, panel API, UI).**
- A reset action that clears the stored `AgentUpdateState` (from `requested`/`downloading`/`applying`/`failed`)
  so the operator can immediately re-push an update. New endpoint (e.g. `POST /api/machines/{id}/update/cancel`
  or `/reset`). A **Cancel / Retry** control on the agent row's update cell. (Resetting state does not kill an
  in-flight download on the agent — see Notes/design for whether to also signal the agent to abort.)

**B. Force reboot (`internal/channel/envelope.go`, agent, panel API, UI).**
- A new agent command to **reboot the host** (Linux `systemctl reboot` / equivalent; agent runs privileged).
  Either a new envelope type or an extension of the existing service-control path (the agent has a
  `ServiceController`, `internal/agent/monitor.go:51`, and a service-control handler, `agentdial.go:258`).
- New endpoint `POST /api/machines/{id}/reboot` + a **Force reboot** button on each agent row, behind a
  **confirm dialog** (it takes the machine down briefly — treat like stop/detach). After reboot the agent
  reconnects on its own (systemd restart).

**C. Reconcile stale update status (`internal/fleet/update.go` + wherever `AgentVersion` is recorded).**
- When an agent reports `AgentVersion` that equals the target/`ServerVersion`, flip any stored
  `AgentUpdateState` that is `failed` (or still in-progress) to **`ok`** (or clear it), so a machine that is
  actually at the target version never shows "Update failed". Do this where the agent's reported version is
  updated (heartbeat/telemetry), not only inside `UpdateAgent`.

## Out of scope

- Changing `AgentUpdateStallTimeout` defaults or the sweep itself (keep it; this adds a manual override and a
  reconcile on top).
- Rebooting the main server; OS-level update of anything but the agent binary.
- The agent self-update download mechanism itself (T-0068).

## Design decisions to settle in review-1 (design-first)

- **Reboot transport & safety:** new envelope type vs. extending service-control; exact host command per OS;
  confirm-dialog copy; what the panel shows during the reboot window (the agent will briefly go offline then
  reconnect). Reboot is sensitive — spell out the guard.
- **Cancel semantics:** does "cancel" only reset the server-side state (operator can re-push), or also tell the
  agent to abort an in-flight download? Recommend the simplest that unblocks re-init.
- **Reconcile trigger point:** the exact place the agent's reported version lands, and how the reconcile avoids
  racing a genuinely new in-progress update.

## Done means

- A stuck/failed update can be reset from the UI and immediately re-pushed; a reboot button reboots the host
  behind a confirm; an agent at the target version shows up-to-date (no stale failed) — `operator_check` passes.
- No regression to the stall sweep, service-control, or normal update push.
- `gofmt`/`go vet`/`go build`/`scripts/test.sh server` green (+ tests: reset clears state; reconcile flips
  failed→ok when reported version hits target; reboot command dispatch); bundle rebuilt.

## Facts this brief relies on

- Update state + sweep + outcome: `internal/fleet/update.go` — `AgentUpdateState{TargetVersion, Status}` (`:41-42`),
  `sweepStalledUpdates` (`:111-141`), `UpdateAgent` version compare (`:184,197-198`), `ServerVersion` (`:71-76`),
  `setUpdateState`/`updateState` (`:98-104`).
- Update routes today (no cancel/reboot): `POST /api/machines/{id}/update`, `POST /api/machines/update-outdated`
  (`internal/panel/api.go:63-64`); service-control note `internal/panel/machines.go:15`.
- Agent service-control path to mirror for reboot: `internal/agent/monitor.go:51` (`ServiceController`),
  `internal/agent/agentdial.go:258` (service-control handler). Agent runs privileged (can reboot).
- Panel UI language English (D-0003); React SPA (T-0047). Agent rows + stop/detach confirm pattern live in
  `web/src/pages/MachinesPage.jsx`.

## Notes for the doer

- **Design-first:** write `review-1.md` covering the reboot command (type/transport/host command/safety),
  the cancel/reset semantics, and the reconcile trigger point + race-safety; STOP for supervisor review.
- Reuse the existing stop/detach **confirm dialog** pattern for Force reboot; keep the terminal/hacker skin.
- Reboot is destructive-adjacent: require explicit confirm, and make the button clearly distinct.
