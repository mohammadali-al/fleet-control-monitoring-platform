# T-0091 review-1 — accepted for v0.8.6

2026-11-29. Reviewed implementation `d7ced234eee3` and append-only log correction
`ffe944e22665`. Declared deployment/docs touches and the new fixture script only;
the brief is unchanged. No application/UI changes or production operations.

The final detached trial merge onto main including T-0092 was clean. A read-only
runner passed the whole `scripts/test.sh` suite and `go vet ./...` (exit 0), with
socket escalation for isolated test listeners. Two builds at the same trial HEAD
produced identical SHA256 values for all six binaries. Shell syntax, warning-level
ShellCheck v0.11.0 and `scripts/test-redis-auth.sh` passed on that final snapshot.
No hook refusal occurred. T-0092 repairs the independently reproduced baseline
disk-event test race; it changes no application behavior.

Review covered native private socket/port 0, Docker unpublished persistent Redis,
DB15, effective operator override readiness, consent before stopping services,
staging isolation, YAML migration refusals, restore failures, owned-container
cleanup and preserving existing Grafana route convergence. Review findings about
four-space session YAML, package-policy optional flags, independent rollback
recovery and unowned Docker Redis removal were corrected before acceptance.

Additional isolated supervisor checks passed:

- Actual password/TOTP login and Caddy forward-auth with generated Docker configs
  and generated native Unix-socket configs: authenticated polling every 15 seconds
  for 120 seconds, Authelia restart, Redis restart and persisted DB15 sessions.
  Postman assertions used local requests with report events disabled. The protected
  upstream was a fixture HTTP backend, not the Fleet application.
- The actual top-level upgrader in disposable Ubuntu 26.04: migration and repeat
  upgrade; custom YAML, manual drop-in, CA and TOTP preservation; Grafana route;
  auth-health and Redis-start failure rollback; `--skip-proxy`. Repeated against
  final committed deployment code. Binaries/systemctl/curl were fixtures, so this
  proves shell/filesystem integration rather than a real systemd host upgrade.
- Actual Ubuntu Redis package transaction through the package guard: original
  policy bytes and mode restored, vendor Redis did not start. Other distributions'
  maintainer behavior is covered by command fixtures, not actual package runs.

Accepted for merge and release. Install, upgrade, rollback and uninstall references
match the managed behavior. Existing `90-session-redis.conf` remains untouched and
continues selecting the operator's localhost Redis; shared Redis data is not owned
or restored by Fleet. No memory fallback is introduced. The live incident's exact
upstream mechanism/triggering commit remains unproven; D-0013 records this limit.

Operator check remains pending: upgrade the affected host using the normal upgrade
script, verify two minutes of authenticated polling and proxy-restart persistence;
confirm a clean install uses managed Redis and Docker publishes no Redis port.
Task state is merged, not closed. No production deployment was performed here.
