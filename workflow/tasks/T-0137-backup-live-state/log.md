## Doer entry

Migrated the Backup page off its 2 s job poll and 30 s status poll onto the T-0133/T-0141 live-state pipeline (`backup.status` over `/ws/events?live=1` and `/api/live/backup.status`), preserving legacy HTTP endpoints (`/api/backup`, `/api/backup/diff`, `/api/backup/server`, `/api/backup/run`, `/api/backup/import`, `/api/backup/schedule`, `/api/backup/reminder/dismiss`) and a legacy-only polling adapter for unsupported servers.

### Backend (`internal/backup`, `internal/fleet`, `internal/panel`)
- **`internal/backup/backup.go`, `diff.go`, `restore.go`**:
  - Added `RunRecord.ID` / `RunResult.RunID` and `BackupNowWithID(ctx, runID)` so manual runs share one stable identity across job start, terminal state, and persisted `last_backup` (and scheduled runs get unique generated IDs). Preserved `BackupNow(ctx)` for existing callers.
  - Added `Service.Now()`, `Service.Wake()`, `Service.OnChange`, `Service.OnTick`, and `Options.CheckInterval`. Wired `AddServer`, `BackupNowWithID`, `SetSchedule`, and `Reminder` to emit change signals outside `s.mu`.
  - Extended `Service.Run(ctx)` to serve as the shared lifecycle evaluating scheduled backups, next-run rollovers, local midnight reminder rollovers, and `ReminderInterval` staleness deadlines against the injectable clock.
  - Added `RestoreOptions.OnArchiveDir` so `restoreFrom` signals T-0134's `Archive.Restored(machine)` as soon as restored archive metadata becomes visible (and on partial/early exit).
- **`internal/fleet/observe.go`**:
  - Added `EventBackup`, `BackupJob.ID`, `StartBackupJob()`, `StartImportJob(overwrite)`, `BackupJobSnapshot()`, and `BackupReminderView(now)` (preserving `StartBackup`, `StartImport`, `BackupJobStatus`, `BackupReminder`, and `DismissBackupReminder`).
  - Captured accepted jobs at creation time under `m.omx` before launching background execution and retained `lastTermJob` + bounded `recentTermJobs` (16 entries) independently of `bjob`, sequencing `Bus.MarkDirty` after owner state updates.
  - Evaluated reminder and schedule `next` rollovers at the owner (`evaluateBackupDeadlines` via `SetObserve`, `OnChange`, and `OnTick`), keeping `BackupReminderView` side-effect-free for live snapshots while preserving once-per-day delivery and dismissal semantics.
- **`internal/panel/observe.go`, `backup.go`, `live_backup.go`**:
  - Registered `backup.status` (`latest` stream) projecting redacted `config`, `schedule` (via `scheduleViewAt` with `o.Backup.Now()`), `last_backup`, `job`, `last_job`, `recent_jobs`, and `reminder` (via `BackupReminderView`).
  - Updated `bkRun` and `bkImport` to use `StartBackupJob()` / `StartImportJob()` so POST responses always return the exact accepted job identity without racing fast completion or consecutive runs. Updated `bkStatus`, `bkAddServer`, `bkSchedule`, and `bkDismiss` to use `o.Backup.Now()` while staying compatible with legacy HTTP callers.

### Frontend (`web/src/lib/backupLive.js`, `web/src/hooks/useBackup.js`, `web/src/pages/BackupPage.jsx`)
- **`web/src/lib/backupLive.js` & `web/src/hooks/useBackup.js`**:
  - Registered `backup.status` on `liveAdapters` with a legacy HTTP adapter (`/api/backup`) used only on unsupported servers.
  - Retired both local `BackupPage` intervals on supported servers (steady-state uses `liveStore`'s conditional 30 s safety cadence); retained the 2 s running poll and reconnect resync solely when `data.legacy === true`.
  - Implemented `createBackupRunTracker` / `reconcileBackupRuns` / `recordSubmittedJob` to correlate run IDs across `job`, `last_job`, `recent_jobs`, and `last_backup`, recover terminal runs across reconnects even when a newer job is running, ignore stale POST responses overtaken by completion, deduplicate replays/two-tab notifications, and render terminal status + one completion comparison per observed terminal run.
  - Implemented `createBackupDiffController` to fence `/api/backup/diff` across superseding `Recompute` requests and server config changes, coalesce initial and completion comparisons for the same state key, and apply `POST /api/backup/server` diffs without redundant GETs.
- **`web/src/pages/BackupPage.jsx` & `web/assets/dist/app.js`**:
  - Migrated `BackupPage` onto `useBackup()`, preserving dirty schedule edits (`schedTouchedRef`), reachability chip, reminder dismissal, import/overwrite confirmation modal, and action error alerts. Rebuilt `web/assets/dist/app.js`.

## Verification

- `npm --prefix web install` and `npm --prefix web run build` passed (`assets/dist/app.js` 693.5kb, `assets/dist/app.css` 48.2kb).
- `node --test web/src/lib/*.test.mjs` passed 50/50 tests (including 4 new suites in `web/src/lib/backupLive.test.mjs` verifying: steady-state request count = 1 initial snapshot + 0 polls across 14 s + 1 conditional `304` at 30 s safety cadence; legacy fallback; POST overtaken by fast completion + consecutive run; reconnect recovery across completed + newer running jobs; scheduled run correlation; and diff fencing + initial/completion coalescing).
- `go test -race -run "TestBackup|TestScheduler|TestReminder|TestRoundTrip|TestRestore|TestEvidenceLiveBinaryAndLegacyUnsupportedMetadata|TestEvidenceLivePullIdlePush" ./internal/panel/... ./internal/backup/... ./internal/fleet/...` passed with 0 data races (covering `TestBackupLiveStreamAdvertisedAndUnavailable`, `TestBackupLiveSnapshotSideEffectFreeRedactedAndMutations`, `TestBackupLiveManualImportFailedAndConsecutiveRecovery`, `TestBackupLiveScheduledRunAndReminderRollover` with fake clock + two open tabs + day rollover, `TestBackupAcceptedJobRaceFreeAgainstOverwrite`, and `TestBackupLiveNoStatusPollingOnSteadyState`).
- `scripts/test.sh server` passed across all server packages (`cmd/fleet-server` and `internal/...`).

<!-- wf: commits=HEAD left=- tests=server:pass,backup-race:pass,web-unit:50/50,build:pass blocked=no -->
