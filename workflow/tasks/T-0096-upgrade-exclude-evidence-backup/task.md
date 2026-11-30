---
id: T-0096
title: upgrade-exclude-evidence-backup
state: merged           # draft | ready | running | blocked | review | changes | merged | closed
touches: [deploy/upgrade-server.sh, deploy/README.md]
tests: []
after: []
shares: {}
model: {codex: "gpt-6.1-sol high"}
operator_check: "Upgrading the main server does NOT copy the evidence archive (<data-dir>/evidence/) into the rollback backup: the pre-upgrade backup contains config, CA, state and the rest of the data dir but excludes the huge evidence segments, so the backup is small and fast regardless of archive size. The disk-space precheck only requires space for the NON-evidence data (not the whole archive). On rollback, the live evidence archive is left intact (not wiped by restoring a backup that omits it). Upgrades no longer fail with 'insufficient disk space to back up' just because evidence is large."
---

## Why

Every upgrade copies the **entire** `/var/lib/fleet-server` data dir — **including the evidence archive**
`<data-dir>/evidence/` (raw packet captures, retention "forever", tens of GB) — into a pre-upgrade rollback
snapshot (`deploy/upgrade-server.sh:633` `cp -a "$FLEET_DATA_DIR" "$BACKUP_DIR/data"`), and the disk precheck
(`:594-597`) demands free space for the whole data dir. Result (field, 2026-11-30): a 25 GB archive makes the
upgrade slow and makes it **fail** with `insufficient disk space in /var/lib to back up /var/lib/fleet-server`
on a 135 GB disk at 98%. The evidence archive does **not** need rollback protection (it's append-only data,
not config/state that an upgrade changes). Exclude it from the backup.

## What to build

**`deploy/upgrade-server.sh` (+ a one-line `deploy/README.md` note).**

1. **Back up the data dir EXCLUDING the evidence archive.** Replace the wholesale
   `cp -a "$FLEET_DATA_DIR" "$BACKUP_DIR/data"` (`:633`) with a copy that **omits `<FLEET_DATA_DIR>/evidence/`**
   (e.g. recreate the dir tree and copy every top-level entry except `evidence`, or `rsync -a --exclude
   'evidence/'` if rsync is available — but don't assume rsync; a portable `find -maxdepth 1` + `cp -a` loop
   is safest). Keep copying **everything else** (CA `ca/`, config/state, projects, monitor jobs, etc.) and
   preserve permissions/ownership exactly as today, including the existing `ca/ca.key` safety check (`:635`).
2. **Fix the disk-space precheck** (`:594-597`): require free space for the **data dir minus the evidence
   archive** (subtract `du -sk "$FLEET_DATA_DIR/evidence"` when it exists), so a large archive no longer blocks
   the upgrade. Keep the existing safety margin.
3. **Protect the live evidence on rollback.** The rollback path restores the data backup; since the backup now
   OMITS `evidence/`, ensure rollback does **not** delete or replace the live `<FLEET_DATA_DIR>/evidence/`
   (restore the non-evidence data over/into the live dir, leaving the existing evidence archive in place). Find
   the rollback/restore of the data dir in this script and make it evidence-safe (never `rm -rf` the live data
   dir in a way that drops evidence, and don't overwrite evidence with the backup's absent copy).
4. `deploy/README.md`: one line noting the pre-upgrade backup excludes the evidence archive (which is
   append-only and preserved in place; not rolled back).

## Out of scope

- Pruning or moving the evidence archive itself (that's the separate evidence-prune work).
- VictoriaMetrics/Grafana data dirs (separate paths, not in fleet-server's data dir).
- `install-server.sh`, the converge logic, proxy config.
- Changing what the archive stores or its layout.

## Done means

- The pre-upgrade backup contains config/CA/state but NOT `evidence/`; backup size ≈ independent of archive
  size; the precheck's required-free is computed without the evidence archive.
- A rollback leaves the live evidence archive intact (verify the restore path cannot drop it).
- A fresh upgrade on a host whose data dir is mostly evidence succeeds where it previously failed on space.
- `bash -n deploy/upgrade-server.sh` clean; `shellcheck deploy/upgrade-server.sh` no new warnings (if
  installed); reason through the backup, precheck, and rollback paths. Do NOT hit GitHub or run a real upgrade.

## Facts this brief relies on

- Wholesale data-dir backup: `deploy/upgrade-server.sh:633` (`cp -a "$FLEET_DATA_DIR" "$BACKUP_DIR/data"`),
  message at `:632` ("backing up $FLEET_DATA_DIR -> $BACKUP_DIR/data"); `FLEET_DATA_DIR=/var/lib/fleet-server`
  (`:76`).
- Disk precheck requires whole-data-dir space: `:594-597` (`data_kb=du -sk "$FLEET_DATA_DIR"`; die
  "insufficient disk space ... to back up $FLEET_DATA_DIR").
- Evidence archive lives at `<FLEET_DATA_DIR>/evidence/` (server archive `evidence.OpenArchive(dataDir)`,
  `internal/fleet/observe.go:67`; segments under `<DataDir>/evidence/<machine>`, `internal/config/config.go:280`).
- CA preserved from `<data>/ca/ca.key` (`:635` safety check) — must keep working.

## Notes for the doer

- Keep it a surgical deploy-script change; don't refactor the surrounding backup/rollback flow beyond the
  three points. The CA, config, and state must still be backed up and restorable exactly as before.
- The rollback-safety point is the subtle one: with evidence omitted from the backup, restoring must not wipe
  the live evidence. Confirm the exact restore commands and make them additive w.r.t. `evidence/`.
