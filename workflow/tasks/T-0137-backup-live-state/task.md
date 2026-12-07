---
id: T-0137
title: backup-live-state
state: merged
touches: [internal/fleet/observe.go, internal/backup/backup.go, internal/backup/diff.go, internal/backup/restore.go, internal/panel/backup.go, internal/panel/observe.go, web/src/pages/BackupPage.jsx, web/assets/dist/app.js]
tests: [server]
after: [T-0136]
shares: {}
model: {codex: "gpt-6.1-sol high"}
---

## Why

Backup runs a 2 s job poll and a separate 30 s status poll. Its completion message and post-run comparison depend on the page observing the right job transition.

## What to build

### Backend

- Register `backup.status` with T-0133. Reuse the redacted projection for configuration, latest backup, job, schedule, suggested schedule and reminder. Publish manual backup and import start and terminal state, scheduled run results, and commits to server settings, schedule and reminder dismissal. Coalesce only state the page can represent while retaining the terminal result of a running job long enough for recovery.
- Assign stable run identities and return the identity of the accepted manual run in its POST response. Capture the accepted job at the owner when it is created, and expose that result through the panel observer while preserving existing callers and response fields. Correlate the identity across start, completion and the backup record, including a fast job or a newly started job racing the response. Sequence after owner updates. Let a reconnect snapshot or bounded replay recover a completed job even if a newer job is running.
- Evaluate the reminder and next-run deadlines at the owner using an injectable clock and one shared lifecycle. Preserve once-per-day delivery and dismissal semantics. Avoid triggering side effects per browser snapshot, and avoid holding status locks across remote work. Keep remote comparisons on `/api/backup/diff` and reuse T-0134's archive-change signal when restore changes become visible. Keep legacy HTTP consumers compatible.

### Frontend

- Use the common subscription and conditional safety scheduler. Retire both local status loops on the supported path and keep the legacy adapter solely for unsupported servers. Render terminal status and re-run the comparison once per observed terminal run, even if a job completes before the submit response or during reconnect. A stale POST or replay must not roll back status or trigger a duplicate comparison. Keep retained last-result and active-run fields independent.
- Preserve the initial/configured and explicit comparison paths, schedule drafts, reachability display, reminder dismiss, import/overwrite confirmation and action errors. Fence comparison responses across superseding requests and configuration changes, and coalesce an initial comparison with a completion comparison when they refer to the same state.

## Out of scope

Backup transport, restore conflict policy, credentials, schedule execution semantics and changes to replication.

## Done means

- Verify manual, scheduled, failed, fast and consecutive run outcomes, a POST overtaken by completion, reconnect across completion, two open tabs and reminder rollover. A job yields one completion comparison per observing page. Connection and configuration races cannot apply stale comparison results.
- The supported steady-state path uses the shared safety cadence, with no 2 s status loop or duplicated comparison. The old-server path and dirty schedule edits still work.

## Facts this brief relies on

- `web/src/pages/BackupPage.jsx:62–90` issues comparison and status GETs and starts the 2 s job timer. `web/src/pages/BackupPage.jsx:133–173` triggers diff on completion and starts the separate 30 s check.
- `internal/panel/backup.go:64–88` composes the redacted status. `internal/panel/backup.go:210–217` and `internal/panel/backup.go:225–240` start jobs and return a job response.
- `internal/backup/diff.go:138–165` runs scheduled backups. `internal/backup/diff.go:184–212` defines reminder timing and persisted delivery. `internal/backup/backup.go:670–681` records the result of a backup run.

## Notes for the doer

Use an isolated backup fixture and fake time. Run `scripts/test.sh server` and `npm --prefix web run build`. Verify and commit regenerated `web/assets/dist/app.js` with the task changes. Record completion, reminder and request-count checks in the task log.
