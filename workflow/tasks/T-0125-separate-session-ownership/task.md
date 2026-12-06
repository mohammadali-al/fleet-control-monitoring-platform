---
id: T-0125
title: Separate live agent session ownership from server release switching
state: draft
touches: [cmd/fleet-server/main.go, cmd/fleet-server/enroll.go, internal/config/config.go, internal/fleet/fleet.go, internal/panel/api.go, internal/panel/ws.go, deploy/install-server.sh, deploy/upgrade-server.sh, deploy/uninstall-server.sh, deploy/systemd/fleet-server.service, deploy/README.md]
tests: [server]
after: [T-0124]
shares: {}
model: {codex: "gpt-6.1-sol high"}
---

## Why

Coexistence protects existing stock sessions. Later releases need to replace the panel and release controller while the runtime serving agents and commands stays up.

## What to build

### Backend

Add a stable fleet runtime that owns the existing manager, both agent connection modes, command queues, live shell state, and artifact listeners for its machines. Expose a private, versioned interface for controller snapshots, events, and mutations. Keep normal agent and command handling in the runtime. Stage a candidate controller alongside the current controller, check readiness and interface compatibility, and fence controller mutations to one owner without restarting the runtime. With a failed switch, retain or restore the previous controller. Existing live streams and operations stay with the runtime throughout.

Keep a per-machine owner mapping at the panel façade. Use it to route per-machine operations and aggregate list and event views. Scope bulk operations to each owning backend and keep incumbent history readable. Stock machines remain on the incumbent by default. Allow an operator-led migration only during a separately authorized idle agent upgrade. Preflight a distinct route or listener for the new owner, preserve identity and settings, fence access through the old path before the new owner can send commands, and retain a tested route back if migration fails. A machine without a supported migration path stays on the incumbent. Cover fresh install, upgrade, rollback, reference settings, and uninstall for the split services.

### Frontend

No source or bundle changes. Preserve existing Machines and command APIs through the façade.

## Out of scope

Hot replacement of the stable runtime, automatic campaigns, update protocol changes, and removing or revoking an incumbent agent to simulate ownership transfer.

## Done means

- Controller switch and rollback preserve connection identities in both modes, commands, shells, and active download streams.
- Stock-owned machines remain operable and remain under one owner during cutover. A failed migration returns the fixture to its prior route and leaves other machines connected.
- Concurrent or superseded controllers cannot both mutate the same runtime. A controller failing compatibility checks never receives write authority.

## Facts this brief relies on

- `cmd/fleet-server/main.go:101` gives the panel the fleet manager as its backend.
- `internal/fleet/fleet.go:590` constructs a per-machine queue that sends through the node link.
- `internal/fleet/agentdial.go:171` closes the previous inbound connection when a replacement is attached.
- `internal/channel/agent.go:136` rejects a second server connection while the agent listener is active.

## Notes for the doer

Use T-0124 for the coexistence route. Preserve the existing proxy trust boundary and separate writable ownership. Use distinct fixture endpoints for migration in both connection modes.
