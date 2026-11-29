# T-0093 log

## Build phase (design in review-1.md, approved)

Built exactly review-1.md.

- **A. Cancel / re-init:** `Manager.CancelAgentUpdate` (internal/fleet/update.go) deletes the stored update
  state and remembers the cancelled request id (`updCanceled`) so late downloading/applying/failed reports
  from it are dropped (a late ok is accepted); `UpdateAgent` clears the tombstone. Route
  `POST /api/machines/{id}/update/cancel`. UI: Cancel update (in progress), Retry + Dismiss (failed) in the
  version cell and the details drawer. Server-side reset only; the agent is not signalled (known edge:
  an agent hung in a download still answers a re-push with "already in progress"; reboot is the escape hatch).
- **B. Force reboot:** service-control gains the `reboot` action (no new envelope). Agent:
  `HostRebooter` (internal/agent/reboot.go; `CanReboot` preflight = supported OS + tool + root, `Reboot` =
  `systemctl reboot --no-block`, fallback `shutdown -r now`; macOS `/sbin/shutdown -r now`); the shared
  `handleServiceControl` acks (`rebooting`) first and runs the host command after `rebootDelay` (2 s).
  Server: `Manager.RebootHost` (internal/fleet/reboot.go) with the guard (typed confirm == machine id, online,
  no update in progress, no running/queued work unless force, 2-min cooldown with check-and-set, agent
  preflight error returned verbatim, old agents -> "too old" 400) and the reboot window state
  (`MachineInfo.reboot`: rebooting / not_observed @3min / overdue @10min; cleared when the agent reconnects
  after being seen offline). Route `POST /api/machines/{id}/reboot` `{confirm, force}`; audit lines at Warn.
  UI: danger icon button + overflow item, type-the-id dialog with "Reboot anyway", reboot chip, back-online toast.
- **C. Reconcile:** `reconcileUpdateVersion` called from `recordAgentVersion` and, via `reconcileUpdates`, from
  `poll()` just before `sweepStalledUpdates` (sweep untouched): failed + version == target -> ok;
  failed + version == ServerVersion != target -> cleared; in-progress flips only on version == target;
  rollback failures and new in-progress updates with a different target are untouched; all under `updMu`.
- `touches` deviation (approved by the supervisor): `internal/agent/servicecontrol.go` edited (one `case`).
  `monitor.go`, `agentdial.go`, `agent_test.go`, `machines_test.go` needed no change (new tests live in new
  files). Skipped from review-1: a server-side "Dismiss" for the reboot chip (entries expire on their own).
- Self-check: gofmt -l . clean; go vet ./... clean; go build ./... ok; scripts/build.sh ok;
  scripts/test.sh server all ok (new: update_cancel_test.go, reboot_internal_test.go, agent reboot tests,
  panel machines_reboot_test.go); race run on the new fleet tests ok; ./web/build.sh rebuilt app.js
  (app.css unchanged). No real reboot is ever executed by a test (runner and probes are injected).

<!-- wf: commits=d32836a left=- tests=server:pass blocked=no -->
