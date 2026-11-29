# D-0013 — Redis-backed panel authentication sessions

**Status:** accepted · **Date:** 2026-11-29

## Context

Successful two-factor authentication became anonymous within seconds while the browser continued
sending the same session cookie. Authelia did not restart. Restoring the previous proxy configs
did not fix it. The operator confirmed that local Redis database 15, selected through a systemd
drop-in, stopped the repeated logout. An isolated reproduction found a possible upstream memory
provider defect, but did not prove the live mechanism or triggering commit.

## Decision

- Provision Redis sessions by default in native and Docker proxy deployments.
- Native uses a Fleet-owned Redis service with a private Unix socket under proxy state, without
  taking ownership of the distribution Redis service or TCP port 6379. Docker uses a pinned Redis
  container on the private Compose network, with no published Redis port.
- Persist Redis state under the proxy state root; use session database 15. Preserve existing
  Authelia drop-ins, including the working `90-session-redis.conf` override.
- Keep installation, upgrade, readiness, rollback, reference configs and uninstall consistent.
  Leave shared OS packages and distribution Redis services alone during Fleet uninstall.

## Consequences

- Native installs need host Redis packages; Docker installs need the pinned image. Redis starts
  before Authelia; persistent session data survives proxy restarts.
- Moving from memory requires one new login. Users, TOTP data, certs, secrets and Fleet data stay.
- The manual override continues taking precedence over generated YAML until the operator chooses
  to remove it. The confirmed finding is the Redis resolution, not a proven upstream diagnosis.
