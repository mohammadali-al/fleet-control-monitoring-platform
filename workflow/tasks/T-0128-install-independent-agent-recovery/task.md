---
id: T-0128
title: Install and verify independent agent activation and rollback
state: draft
touches: [cmd/fleet-agent/main.go, internal/config/config.go, internal/agent/update.go, internal/agent/servicecontrol.go, internal/agent/watchdog_wire.go, internal/agent/worker.go, internal/agent/monitor.go, internal/agent/agentdial.go, internal/enroll/install.go, internal/onboard/ssh.go, deploy/systemd/fleet-watchdog.service, deploy/README.md]
tests: [agent, server]
after: [T-0127]
shares: {}
model: {codex: "gpt-6.1-sol high"}
---

## Why

Reconnect alone cannot prove that the candidate started. The recovery process must be usable if the candidate cannot execute, including after a host reboot.

## What to build

### Backend

Add a supervisor entry point installed in a separate stable path from a trusted bootstrap image. Its service and journal must survive replacement of the agent binary. Wire the configured shared journal for workers and monitors in both connection modes. Require supervisor readiness and a verified bootable previous slot before enabling the new path.

Verify complete image, exact size, SHA-256, version, OS, and architecture against T-0126's manifest. Stage on the installation filesystem with permissions and ownership set. Flush the verified files and directories and write activation intent before atomically changing which slot the service runs. Serialize activation, commit, and restore with the same interprocess lock. Record enough state to resolve an interrupted switch by inspecting the selected slot. Keep state and configuration readable by the previous image during trial.

Require readiness and actual running image identity from a new launch bound to the transaction. Provide a commit interface that also requires authenticated application health proof. T-0129 supplies the production exchange, so keep remote enablement gated here. On restart or trial failure, restore and restart the previous slot and confirm local readiness. Preserve the journal and verified backup through errors, retry recoverable failures, and record recovery required if restore cannot complete. Resolve inherited legacy pending records before enabling the new path.

Cover fresh install, upgrade, rollback, reference settings, and uninstall for supported systemd and launchd layouts. Keep unmanaged or unsupported layouts ineligible for v2 activation.

### Frontend

None.

## Out of scope

Fleet v2 negotiation, automatic policy, and replacement of the stable recovery executable by ordinary agent updates.

## Done means

- Crash fixtures recover at each journal and slot-selection boundary. A candidate that cannot start is rolled back even after a supervisor restart.
- An ordinary reconnect by the old process cannot commit. An unsupported layout, failed verification, or unavailable backup blocks activation.
- Restore or restart failure retains the verified previous slot and actionable journal. Retry or boot recovery continues where possible.
- Worker and monitor fixtures in both connection modes resolve inherited legacy state before advertising readiness.

## Facts this brief relies on

- `internal/agent/update.go:232` signals commit inside the current reconnect callback before its version comparison.
- `internal/agent/update.go:519` ignores the backup restore error on restart failure.
- `internal/agent/watchdog_wire.go:609` restores the backup in the watchdog expiry path.
- `deploy/systemd/fleet-watchdog.service:15` runs the watchdog from the ordinary fleet-agent binary path.
- `internal/agent/servicecontrol.go:97` uses launchctl to restart the macOS agent service.

## Notes for the doer

Use isolated service-manager and filesystem fault fixtures. Keep existing service overrides and credentials available to the previous slot. Use new files for the supervisor implementation and new service definitions.
