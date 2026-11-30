---
id: T-0097
title: upgrade-exclude-archive-fix
state: ready            # draft | ready | running | blocked | review | changes | merged | closed
touches: [deploy/upgrade-server.sh, deploy/README.md]
tests: []
after: []
shares: {}
model: {codex: "gpt-6.1-sol high"}
operator_check: "The upgrade's pre-upgrade backup excludes the SERVER's evidence archive, which lives at <data-dir>/archive/ (NOT <data-dir>/evidence/). T-0096 excluded the wrong directory name so the huge archive was still copied; this corrects it. Backup, disk precheck, and rollback all target <data-dir>/archive/. Upgrading a server with a large archive is small/fast and does not fail on 'insufficient disk space to back up'."
---

## Why

T-0096 made the upgrade backup exclude `<data-dir>/evidence/` — but the **server's** evidence archive is at
`<data-dir>/archive/`, not `evidence/` (`internal/evidence/archive.go:20` `const ArchiveDir = "archive"`,
`:95` `root := filepath.Join(dataDir, ArchiveDir)`; `evidence/<machine>` is the **agent's** local path). So
the exclusion targets a directory that does not exist on the main server, and the real 11–25 GB `archive/`
is still copied — the upgrade still crawls and still fails with `insufficient disk space to back up`
(field, 2026-11-30: `…/data/archive = 11G` growing). Correct the excluded directory name.

## What to build

**`deploy/upgrade-server.sh` (+ `deploy/README.md`).** Everything T-0096 added is correct except the
directory NAME. Change the excluded subdir from `evidence` to **`archive`** in all three places:

1. **Backup loop:** skip `<FLEET_DATA_DIR>/archive` (the entry named `archive`) instead of `evidence` when
   copying the data dir into `$BACKUP_DIR/data`. (Keep copying CA `ca/`, config/state, everything else;
   preserve perms/ownership; keep the `ca/ca.key` safety check.)
2. **Disk precheck:** subtract `du -sk "$FLEET_DATA_DIR/archive"` (when present) from the required-free, not
   `evidence`.
3. **Rollback restore:** leave the live `<FLEET_DATA_DIR>/archive/` in place (skip the entry named `archive`
   when restoring), so a rollback never wipes the live archive.
4. `deploy/README.md`: fix the note to say the backup excludes the evidence **archive** (`<data>/archive/`).

Belt-and-suspenders: it is fine to exclude BOTH `archive` and `evidence` (in case any deployment has an
agent-style `evidence/` dir too), but `archive` is the one that matters on the main server.

## Out of scope

- Everything else in the upgrade/rollback flow (T-0096's structure is otherwise correct — just the name was wrong).
- Pruning/moving the archive; VictoriaMetrics/Grafana dirs; install-server.sh; Go code.

## Done means

- Backup, precheck, and rollback all reference `<data-dir>/archive/` (the real server archive); the pre-upgrade
  backup no longer contains `archive/`; precheck's required-free excludes the archive size.
- A fresh upgrade on a host whose data dir is mostly `archive/` succeeds where it previously failed on space.
- `bash -n deploy/upgrade-server.sh` clean; `shellcheck` no new warnings (if installed). Reason through the
  empty-archive, large-archive, and rollback cases. Do NOT hit GitHub or run a real upgrade.

## Facts this brief relies on

- Server archive dir name: `internal/evidence/archive.go:19-20` (`ArchiveDir = "archive"`), `:95`
  (`filepath.Join(dataDir, ArchiveDir)`), opened by `internal/fleet/observe.go:67`.
  Field confirmation: `/var/backups/fleet-server/upgrade-*/data/archive` was the 11 GB item.
- T-0096 added the evidence-exclusion backup/precheck/rollback logic in `deploy/upgrade-server.sh` (search for
  `evidence` — those occurrences are the ones to change to `archive`).

## Notes for the doer

- Surgical: this is correcting a directory name (`evidence` → `archive`) in the three spots T-0096 added, plus
  the README line. Do not refactor. Keep CA/config/state backed up and restorable exactly as before.
