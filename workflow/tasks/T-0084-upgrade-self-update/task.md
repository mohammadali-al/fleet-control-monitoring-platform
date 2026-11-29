---
id: T-0084
title: upgrade-self-update
state: merged           # draft | ready | running | blocked | review | changes | merged | closed
touches: [deploy/upgrade-server.sh, deploy/install-server.sh, deploy/README.md]
tests: []
after: []
shares: {}
model: {claude: "sonnet high"}
operator_check: "(1) Running an OLD/stale `/usr/local/lib/fleet/upgrade-server.sh` (one predating a newly-bundled component) now re-fetches the latest upgrade-server.sh and re-execs it BEFORE doing the upgrade, so the upgrade always runs current logic (installs newly-bundled services like VictoriaMetrics/Grafana and refreshes the local scripts). Air-gapped/offline: if the re-fetch fails, it warns and continues with the local copy instead of hard-failing; no infinite re-exec loop; a fresh curl|bash run is unaffected. (2) Re-running an upgrade when VictoriaMetrics/Grafana are ALREADY at their pinned versions does NOT re-download them — it prints a clear 'already at vX, skipping download' and only converges the unit/config; a download that IS needed is cached and reused across runs/rollback."
---

## Why

A stale locally-installed `upgrade-server.sh` is **self-perpetuating**: it runs its own old logic and never
updates itself, so it can silently skip components bundled after it was installed. Confirmed in the field
(2026-11-29): an operator's first install predated T-0067 (which added `converge_victoriametrics`/`converge_grafana`
AND the local-script self-refresh, commit `4cc29b3`). Running `sudo /usr/local/lib/fleet/upgrade-server.sh`
upgraded `fleet-server` to 0.7.2 but **never installed VictoriaMetrics** (no unit, no binary) — History had no
backend — because the stale script had neither the converge nor the self-refresh. The self-refresh at the end
(`deploy/upgrade-server.sh:612-620`) only helps once you are already running a version that has it — a chicken-and-egg
trap for every deployment whose last upgrade predates the feature. The fix is to make `upgrade-server.sh`
**self-update first**.

## What to build

**`deploy/upgrade-server.sh` only (plus a `deploy/README.md` note).**

1. **Self-update preamble.** Very early in the run — before the version check, before any converge or binary
   work — the script re-fetches the **latest** `upgrade-server.sh` and **re-execs** it with the original
   arguments, so the upgrade always runs current logic.
   - Reuse the existing fetch/ref resolution the script already uses for `install-server.sh`
     (`source_installer_lib`, `:432-448`): the same `FLEET_REPO`, the `RESOLVED_TAG`-or-`main` `raw_ref`, and the
     raw.githubusercontent.com URL (`deploy/upgrade-server.sh`). Download to a temp file, make it executable.
   - **Re-exec** the fetched script passing through every original CLI arg (`--skip-proxy`, `--token`, `--repo`,
     etc.) and preserving root. Use `exec` so there is no double-run.
2. **Loop guard.** Set an env marker (e.g. `FLEET_UPGRADE_SELF_UPDATED=1`) before re-exec and skip the self-update
   when it is already set, so the fetched copy does not re-fetch again — exactly one hop, never a loop.
3. **Skip when already fresh / offline fallback.**
   - If the script is invoked directly from a fresh source (curl|bash, or a repo clone passed via the existing
     `UPGRADE_SCRIPT_DIR` logic) the marker path still protects it; a fresh run must not break.
   - If the re-fetch **fails** (air-gapped/offline, GitHub unreachable): **warn and continue** with the current
     local script — never hard-fail the upgrade on a self-update fetch error.
   - Optional integrity: if the script already verifies release assets by SHA-256 elsewhere, apply the same
     trust level here; otherwise HTTPS from the pinned `FLEET_REPO` matches the existing `install-server.sh`
     fetch trust model — do not invent a weaker one.
4. Keep the end-of-run local-script refresh (`:612-620`) as is (it still updates `install-server.sh` and, now
   redundantly but harmlessly, `upgrade-server.sh`).
5. `deploy/README.md` §5 (Upgrading): one line noting the upgrader self-updates to the latest script first.

**Part B — don't re-download unchanged components (`deploy/install-server.sh` binary installers).**

6. **Robust version guard (no needless download).** VM and Grafana already gate the download behind a
   `--version` match (`install_victoriametrics_binary` `:878`, `install_grafana_binary` `:911`). Verify each
   guard actually matches the real `--version` output of the installed binary (the Grafana string match is the
   likely-brittle one), so an already-pinned component is a true no-op. When skipping, print a clear
   `already at vX.Y.Z, skipping download` line (today a skip is silent, which hides that it was fast).
7. **Local tarball cache.** When a download IS needed, cache the verified tarball under a stable dir
   (e.g. `/var/cache/fleet/`) keyed by `name + version + sha256`, and reuse it if already present — so a
   needed (re)download happens at most once per version and a rollback/re-run does not re-fetch over the
   network. Keep the existing SHA-256 verification; a cached file must still pass it before use.

## Out of scope

- Proxy logic, the converge/unit/config rendering, rollback/health-check flow, Go code.
- Changing WHICH components are bundled or their pinned versions.
- Any new asset-signing scheme beyond the existing SHA-256 trust model.

## Done means

- A stale local `upgrade-server.sh` (simulate: an older copy) re-fetches + re-execs the current one before
  upgrading; the resulting run installs newly-bundled services.
- Exactly one re-exec hop (loop guard verified); original args preserved; still runs as root.
- Offline re-fetch failure → warn + continue on the local copy, upgrade still completes.
- A fresh `curl | sudo bash` run behaves exactly as today (no regression).
- An upgrade with VM/Grafana already at their pinned versions downloads NOTHING for them and says so; a
  needed download is cached and a second run / rollback reuses the cache (still SHA-256 verified).
- `shellcheck deploy/upgrade-server.sh deploy/install-server.sh` clean (or no new warnings); a `--help`/dry
  parse still works.

## Facts this brief relies on

- VM/Grafana converge + the local-script self-refresh were added together in `4cc29b3` (T-0067); pre-T-0067
  local scripts have neither.
- Existing fresh-fetch + ref resolution to copy: `deploy/upgrade-server.sh:432-448` (`source_installer_lib`,
  `raw_ref`, `raw.githubusercontent.com/${FLEET_REPO}/${raw_ref}/deploy/install-server.sh`).
- End-of-run local refresh to keep: `deploy/upgrade-server.sh:612-620`.
- `converge_victoriametrics`/`converge_grafana` are called unconditionally at `:840-841`.
- Installed location of the local script: `/usr/local/lib/fleet/upgrade-server.sh`; README upgrade section:
  `deploy/README.md:95-110`.
- Existing per-binary version guards to robustify + the pins: `install_victoriametrics_binary`
  (`deploy/install-server.sh:878`, pin `:57`), `install_grafana_binary` (`:911`, pin `GRAFANA_VERSION=11.6.1`
  `:60`). Both download only if missing or the `--version` grep fails; the Grafana grep (`grep -q "version
  ${GRAFANA_VERSION}"`) is the one to confirm against real output.

## Notes for the doer

- This is a bootstrap/self-update: test the loop guard carefully — the fetched copy MUST see
  `FLEET_UPGRADE_SELF_UPDATED` and not re-fetch. A broken guard is an infinite re-exec.
- Deploy scripts have no Go test group (`tests: []`); verify with `shellcheck`, a syntax parse
  (`bash -n`), and by reasoning through the stale-copy, fresh-curl, and offline paths. Do not actually hit
  GitHub in the task.
- Keep the change minimal and inside `deploy/upgrade-server.sh`; do not refactor the surrounding flow.
