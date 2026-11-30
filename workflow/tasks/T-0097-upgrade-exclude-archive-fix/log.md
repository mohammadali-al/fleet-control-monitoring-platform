## 2026-11-30 - T-0097 implementation

Confirmed the brief's facts: the server opens its evidence archive under
`<data-dir>/archive/`; the upgrader excluded `evidence/` instead.

Changed the disk-precheck subtraction, backup exclusion, and both rollback loop
exclusions to `archive`. Updated the associated comments and README path. Kept
CA/config/other-state copying and restoring, ownership/permissions handling, and
the `ca/ca.key` backup safety check unchanged.

Validation:
- `bash -n deploy/upgrade-server.sh`: passed (exit 0).
- `shellcheck deploy/upgrade-server.sh`: unavailable (command not found, exit 127);
  warnings could not be assessed.
- `git diff --check`: passed.
- Empty archive: its directory allocation is subtracted when present, and its
  entry is skipped during backup; an absent archive leaves subtraction disabled.
- Large archive: its `du -sk` size is subtracted from the data backup requirement,
  retaining the existing 102400 KiB margin, and its contents are not copied.
- Rollback: the live archive is skipped when setting failed state aside; archive
  entries in the backup are also skipped when restoring. CA and all other state
  continue through the existing restore logic.

These cases were reasoned through by inspection. No GitHub access or real upgrade
was performed. No background processes or temporary directories were created.

<!-- wf: commits=HEAD left=none tests=bash-n:pass,shellcheck:not-installed,diff-check:pass blocked=no -->
