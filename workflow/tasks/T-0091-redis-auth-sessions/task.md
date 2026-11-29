---
id: T-0091
title: redis-auth-sessions
state: merged
touches: [deploy/install-server.sh, deploy/upgrade-server.sh, deploy/uninstall-server.sh, deploy/authelia/configuration.yml, deploy/proxy/compose.yml, deploy/README.md, deploy/REQUIREMENTS.md, README.md]
tests: [server, scripts/test-redis-auth.sh]
after: [T-0067, T-0084]
shares: {}
model: {codex: "inherited"}
operator_check: "Upgrade the affected native single-domain installation: preserve 90-session-redis.conf, remain authenticated across polling for two minutes, and preserve Redis sessions across proxy restart. Verify a clean install uses managed Redis and Docker publishes no Redis port."
---

## Why
The operator confirmed local Redis database 15 stopped repeated loss of fully authenticated
Authelia sessions without a cookie change or process restart. Make Redis the managed deployment
default so installs/upgrades need no emergency manual session-storage repair. The upstream
mechanism and triggering commit on the live host remain unproven (D-0013).

## What to build
### Deployment

1. Native: provision Redis server/client packages through the existing supported package-manager
   and consent conventions. Use a Fleet-owned `fleet-redis.service`, running as `fleet-proxy`,
   with a private Unix socket under `${FLEET_PROXY_STATE_DIR}/redis/`, TCP disabled, persistent
   sessions and database 15. Do not configure, stop or own the distribution Redis service or an
   existing Redis on port 6379. DESTDIR staging must not change the host.
2. Docker: add a private Redis service, persistent proxy-state data, a readiness healthcheck and
   Authelia dependency; publish no Redis port. Pin `redis:7.4.12-alpine` (verified in the official
   image manifest on 2026-11-29). Render native socket/port 0 or Docker `redis`/6379, database 15.
   Keep both domain modes and reference configs consistent.
3. Install/re-run: prepare state ownership before starting services; adopt the new Redis settings
   in existing generated configs without replacing users, secrets, certs or unrelated custom
   configuration. Start/check Redis before Authelia; fail clearly when Redis is unavailable.
4. Upgrade: reuse installer helpers and include Redis in backup, convergence, readiness and
   rollback. Preserve operator drop-ins byte for byte, especially the working native
   `/etc/systemd/system/fleet-authelia.service.d/90-session-redis.conf` selecting localhost Redis
   database 15. Do not remove or redirect its endpoint. Respect `--skip-proxy` and package consent;
   preserve upgrade flags/state when sourcing installer helpers. Existing current-version
   installs can use the normal `--force` convention.
5. Uninstall: remove Fleet-owned Redis service/config; preserve state by default and remove it
   only through explicit purge. Leave shared packages, distribution service and operator drop-ins
   alone. Clean up only Fleet-owned resources.
6. Update requirements, deploy/root README and reference configs. Explain migration, one-time
   re-login, persistence/readiness, manual override preservation, idempotence and rollback.

### Application

No frontend or Go application changes are needed. Keep policies, cookie lifetime and users/TOTP.

### Verification

Add repeatable `scripts/test-redis-auth.sh` with isolated staging roots/command fixtures. Exercise
both proxy/domain modes, package refusal, existing-config migration/re-run preservation, manual
override preservation, persistence/readiness, upgrade ordering/rollback and uninstall ownership.
Exercise real Redis in isolation if available; distinguish runtime checks from render checks and
report whether real Caddy/Authelia login was exercised. Run shell syntax checks, shellcheck when
available, `scripts/build.sh` and server tests. Supervisor runs whole-suite trial-merge checks.

## Out of scope
No production commands or secret access, application/UI changes, upstream fork, memory fallback,
automatic removal of manual overrides, unrelated workflow tooling, or doer version/release edits.

## Done means
- Native/Docker fresh installs and upgrades use Redis, exposing no new public Redis endpoint.
- Session settings/data survive repeat install/upgrade and proxy restart; start ordering and
  readiness failures are explicit. Working manual overrides and existing data survive.
- Rollback restores previous proxy config/units and handles new Redis resources without disabling
  shared host services. Uninstall honors ownership and preservation/purge boundaries.
- References/docs agree with generated behavior; isolated deployment checks, build and tests pass.

## Facts this brief relies on
- Renderers and current Redis-free sessions: `deploy/install-server.sh:1259` and
  `deploy/install-server.sh:1307`; Compose renderer: `deploy/install-server.sh:1336`.
- Native proxy service renderer: `deploy/install-server.sh:1615` (PartOf/Requires fleet-proxy).
- Package installation/preflight: `deploy/install-server.sh:473`, `deploy/install-server.sh:548`.
- Upgrade sources installer helpers and backs up/regenerates configs:
  `deploy/upgrade-server.sh:514`, `deploy/upgrade-server.sh:936`.
- Uninstall owns an explicit service list and cleanup helper: `deploy/uninstall-server.sh:54`,
  `deploy/uninstall-server.sh:531`; proxy-state deletion is gated on purge.
- `scripts/wf:81` leaves review/merge as supervisor stubs; use the manual reviewed workflow.

## Notes for the doer
- Read AGENTS.md, enforced rules, this brief and D-0013. The user explicitly authorized writing
  the task, implementation, commit, merge and push; no second run authorization is needed.
- Run `scripts/wf start T-0091` in the assigned isolated worktree before implementation. Do not
  edit task state, instructions, decisions or generated files; those are the supervisor's.
- Commit code and append-only log with wf footer; do not push/merge/publish releases or run the
  installer/upgrader/uninstaller against this workstation. Stop on hook refusal.
