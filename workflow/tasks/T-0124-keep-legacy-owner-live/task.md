---
id: T-0124
title: Keep the incumbent fleet owner live during the first server deployment
state: draft
touches: [cmd/fleet-server/main.go, deploy/install-server.sh, deploy/upgrade-server.sh, deploy/uninstall-server.sh, deploy/README.md]
tests: [server]
after: []
shares: {}
model: {codex: "gpt-6.1-sol high"}
---

## Why

The existing server upgrade stops the process that owns the fleet's agent connections. The first compatible deployment must keep that process alive, including while the new panel entry point is enabled or rolled back.

## What to build

### Backend

Add an explicit coexistence deployment mode. Start a separate loopback panel façade through a dedicated entry point that does not start a fleet manager. Forward incumbent panel HTTP and WebSocket requests through the existing authenticated ingress, preserving the operator identity supplied by that ingress. Keep existing agent and artifact endpoints bound to the incumbent process. Do not mount its writable state in the façade, publish new binaries over the incumbent release, or start a competing dialer.

Preflight both the incumbent and candidate routes before changing where new panel requests land. Existing panel WebSockets can finish through their original routes. If the ingress cannot switch without interrupting those streams, keep the incumbent route and reject live cutover. Provide a route-only rollback. Cover fresh install choices, incumbent coexistence, rollback, reference settings, and uninstall. Uninstall of the façade must preserve the incumbent service, release files, and state. Preserve existing operator overrides and secrets.

### Frontend

No source or bundle changes. Serve the incumbent panel at its existing URLs under the same authentication policy.

## Out of scope

Taking over established agent sockets, transferring cohorts, changing the agent protocol, and scheduling updates. The ordinary stop/start path remains available as a separate deployment choice that requires a restart.

## Done means

- A stock fixture keeps the same authenticated connections for both agent connection modes during activation and rollback of the façade. Include a worker and a monitor.
- A running command, an open shell, and an in-flight legacy download continue across activation and rollback.
- A failed preflight leaves traffic on the incumbent. The coexistence path never stops the incumbent service, writes its data directory, or replaces an incumbent release file.

## Facts this brief relies on

- `deploy/upgrade-server.sh:633` stops `fleet-server.service` in the current upgrade path.
- `cmd/fleet-server/main.go:78` opens the fleet manager with the server configuration and data directory.
- `internal/fleet/fleet.go:502` cancels each node in `Manager.Close`.
- `deploy/README.md:11` shows that the server-dial agent channel bypasses the panel proxy.

## Notes for the doer

Use isolated stock-binary and ingress fixtures. Test route changes independently of agent traffic. Preserve authentication and never expose the loopback upstream directly.
