#!/usr/bin/env bash
# Isolated staging/command fixtures. No host services, packages or live data.
set -euo pipefail
cd "$(dirname "$0")/.."
REPO_DIR="$PWD"
TEST_ROOT="$(mktemp -d /tmp/fleet-redis-test.XXXXXX)"
finish_tests() {
  local result=$?
  if [ "$result" -ne 0 ]; then
    echo "Fixture failure; final installer output:" >&2
    tail -n 25 "$TEST_ROOT/"*.log >&2 || true
  fi
  rm -rf "$TEST_ROOT"
  return "$result"
}
trap finish_tests EXIT
export FLEET_INSTALL_LIB_ONLY=1 DESTDIR="$TEST_ROOT/root"
# shellcheck source=../deploy/install-server.sh
source deploy/install-server.sh
TMP_DIR="$TEST_ROOT/tmp"
mkdir -p "$TMP_DIR"
fail() { echo "FAIL: $*" >&2; exit 1; }
has() { grep -q -- "$2" "$1" || fail "$1 missing $2"; }
same() { cmp -s "$1" "$2" || fail "$1 differs from $2"; }
export CALLS="$TEST_ROOT/calls"
: > "$CALLS"
# These command fixtures make unexpected host-facing actions observable.
mkdir -p "$TEST_ROOT/commands"
cat > "$TEST_ROOT/commands/redis-cli" <<'CMD'
#!/usr/bin/env bash
printf 'redis-cli %s\n' "$*" >> "$CALLS"
case "$*" in
  *'-h 127.0.0.1 -p 6379 -n 15 ping'*) [ "${OVERRIDE_DOWN:-0}" = 0 ] || exit 1 ;;
esac
[ "${REDIS_DOWN:-0}" = 0 ] || exit 1
echo PONG
CMD
cat > "$TEST_ROOT/commands/systemctl" <<'CMD'
#!/usr/bin/env bash
printf 'systemctl %s\n' "$*" >> "$CALLS"
case "$*" in
  show*) printf '%s\n' "${EFFECTIVE_ENV:-}" ;;
  *start*) [ "${START_FAIL:-0}" = 0 ] ;;
  is-active*) exit 1 ;;
  is-enabled*) exit 1 ;;
esac
CMD
cat > "$TEST_ROOT/commands/docker" <<'CMD'
#!/usr/bin/env bash
printf 'docker %s\n' "$*" >> "$CALLS"
case "$*" in
  *'exec -T redis redis-cli'*) [ "${REDIS_DOWN:-0}" = 0 ] || exit 1; echo PONG ;;
  *) [ "${START_FAIL:-0}" = 0 ] ;;
esac
CMD
chmod +x "$TEST_ROOT/commands/"*
export PATH="$TEST_ROOT/commands:$PATH"
export EFFECTIVE_ENV='' OVERRIDE_DOWN=0 REDIS_DOWN=0 START_FAIL=0

for mode in native docker; do
  for domain in single two; do
    (
      TMP_DIR="$TEST_ROOT/tmp-$mode-$domain"
      mkdir -p "$TMP_DIR"
      DESTDIR="$TEST_ROOT/$mode-$domain"
      # Values consumed by sourced/extracted installer and upgrade helpers.
      # shellcheck disable=SC2034
      FLEET_PROXY_MODE="$mode" FLEET_DOMAIN_MODE="$domain"
      # Values consumed by sourced/extracted installer and upgrade helpers.
      # shellcheck disable=SC2034
      # Values consumed by sourced renderers.
  # shellcheck disable=SC2034
  FLEET_PANEL_DOMAIN=fleet.example.test FLEET_AUTH_DOMAIN=auth.fleet.example.test
      mkdir -p "$DESTDIR"
      # Exercise the install main path, with binary downloads replaced only.
      install_victoriametrics_binary() { :; }
      install_grafana_binary() { :; }
      install_native_proxy_binaries() { :; }
      mkdir -p "$TEST_ROOT/bin"
      printf 'fixture-server\n' > "$TEST_ROOT/bin/fleet-server"
      printf 'fixture-agent\n' > "$TEST_ROOT/bin/fleet-agent"
      main --non-interactive --no-install --no-start --bin-dir "$TEST_ROOT/bin" --panel-domain fleet.example.test --tls-mode internal --admin-password fixture-only > "$TEST_ROOT/install-$mode-$domain.log" 2>&1
      cfg="$DESTDIR$FLEET_PROXY_DIR/authelia/configuration.yml"
      compose="$DESTDIR$FLEET_PROXY_DIR/compose.yml"
      has "$cfg" 'database_index: 15'
      has "$cfg" "expiration: '8h'"
      if [ "$mode" = native ]; then
        has "$cfg" "port: 0"
        has "$cfg" "$FLEET_PROXY_STATE_DIR/redis/redis.sock"
        has "$DESTDIR$FLEET_PROXY_DIR/redis.conf" '^port 0$'
        has "$DESTDIR$FLEET_PROXY_DIR/redis.conf" '^appendonly yes$'
        has "$DESTDIR/etc/systemd/system/fleet-authelia.service" '^Requires=fleet-redis.service$'
        has "$DESTDIR/etc/systemd/system/fleet-redis.service" '^User=fleet-proxy$'
        has "$DESTDIR/etc/systemd/system/fleet-redis.service" 'redis-cli.*-n 15 ping'
        [ "$(stat -c %a "$DESTDIR$FLEET_PROXY_STATE_DIR/redis")" = 700 ] || fail 'native state mode'
      else
        has "$cfg" "host: 'redis'"
        has "$compose" 'image: redis:7.4.12-alpine'
        has "$compose" 'condition: service_healthy'
        awk '/^  redis:/{s=1;next} /^  [a-z]/{s=0} s && /ports:/{exit 1}' "$compose" || fail 'published Redis port'
      fi
      if [ "$domain" = single ]; then has "$cfg" '/authelia'; else has "$cfg" 'https://auth.fleet.example.test'; fi
      # Convert to an old memory config; add unrelated custom values and retained state.
      awk '/^  redis:/{s=1;next} s && /^  [^ ]/{s=0} !s{print}' "$cfg" > "$cfg.old"
      mv "$cfg.old" "$cfg"
      printf '\n# operator customization\ntelemetry:\n  metrics:\n    enabled: true\n' >> "$cfg"
      printf 'fixture users\n' > "$DESTDIR$FLEET_PROXY_STATE_DIR/authelia/users.yml"
      printf 'fixture TOTP sqlite\n' > "$DESTDIR$FLEET_PROXY_STATE_DIR/authelia/db.sqlite3"
      printf 'fixture AOF\n' > "$DESTDIR$FLEET_PROXY_STATE_DIR/redis/appendonly.aof"
      if [ "$mode" = docker ]; then
        awk '/^  redis:/{s=1;next} s && /^  [^ ]/{s=0} !s{print}' "$compose" > "$compose.old"
        mv "$compose.old" "$compose"
        printf '\nx-fixture: preserved\n' >> "$compose"
      fi
      mkdir -p "$DESTDIR/etc/systemd/system/fleet-authelia.service.d"
      dropin="$DESTDIR/etc/systemd/system/fleet-authelia.service.d/90-session-redis.conf"
      printf '[Service]\nEnvironment=AUTHELIA_SESSION_REDIS_HOST=127.0.0.1\nEnvironment=AUTHELIA_SESSION_REDIS_PORT=6379\nEnvironment=AUTHELIA_SESSION_REDIS_DATABASE_INDEX=15\n' > "$dropin"
      cp "$dropin" "$TEST_ROOT/dropin-$mode-$domain"
      sha256sum "$DESTDIR$FLEET_PROXY_STATE_DIR/secrets/"* "$DESTDIR$FLEET_PROXY_STATE_DIR/certs/"* "$DESTDIR$FLEET_PROXY_STATE_DIR/authelia/"* "$DESTDIR$FLEET_PROXY_STATE_DIR/redis/"* > "$TEST_ROOT/state-$mode-$domain"
      main --non-interactive --no-install --no-start --bin-dir "$TEST_ROOT/bin" > "$TEST_ROOT/rerun-$mode-$domain.log" 2>&1
      has "$cfg" 'database_index: 15'
      has "$cfg" 'operator customization'
      has "$cfg" 'enabled: true'
      [ "$mode" != docker ] || has "$compose" '^x-fixture: preserved$'
      sha256sum -c "$TEST_ROOT/state-$mode-$domain" > /dev/null
      same "$dropin" "$TEST_ROOT/dropin-$mode-$domain"
      cp "$cfg" "$TEST_ROOT/config-once"
      [ "$mode" != docker ] || cp "$compose" "$TEST_ROOT/compose-once"
      migrate_proxy_redis
      same "$cfg" "$TEST_ROOT/config-once"
      [ "$mode" != docker ] || same "$compose" "$TEST_ROOT/compose-once"
      # Backup/rollback helpers work only within this staged filesystem.
      BACKUP_DIR="$TEST_ROOT/backup-$mode-$domain"
      backup_proxy_redis
      [ -f "$BACKUP_DIR/proxy/redis-state/appendonly.aof" ] || fail 'state backup'
      if [ "$mode" = native ]; then
        cp "$DESTDIR/etc/systemd/system/fleet-redis.service" "$TEST_ROOT/unit-once"
        printf 'failed upgrade\n' > "$DESTDIR/etc/systemd/system/fleet-redis.service"
        printf 'failed upgrade\n' > "$DESTDIR$FLEET_PROXY_DIR/redis.conf"
        restore_proxy_redis
        same "$DESTDIR/etc/systemd/system/fleet-redis.service" "$TEST_ROOT/unit-once"
        has "$DESTDIR$FLEET_PROXY_DIR/redis.conf" '^port 0$'
      fi
      same "$dropin" "$TEST_ROOT/dropin-$mode-$domain"
      # Only Fleet-owned resources are removed; both package/vendor Redis and drop-ins survive.
      mkdir -p "$DESTDIR/etc/redis" "$DESTDIR/usr/bin"
      printf 'shared\n' > "$DESTDIR/etc/systemd/system/redis-server.service"
      printf 'shared\n' > "$DESTDIR/etc/redis/redis.conf"
      printf 'package binary\n' > "$DESTDIR/usr/bin/redis-server"
      DESTDIR="$DESTDIR" bash deploy/uninstall-server.sh --yes --non-interactive > "$TEST_ROOT/uninstall-$mode-$domain.log"
      [ ! -e "$DESTDIR/etc/systemd/system/fleet-redis.service" ] || fail 'owned unit survived'
      [ -f "$DESTDIR$FLEET_PROXY_STATE_DIR/redis/appendonly.aof" ] || fail 'sessions lost without purge'
      same "$dropin" "$TEST_ROOT/dropin-$mode-$domain"
      [ -f "$DESTDIR/etc/systemd/system/redis-server.service" ] || fail 'vendor unit removed'
      [ -f "$DESTDIR/etc/redis/redis.conf" ] || fail 'vendor config removed'
      [ -f "$DESTDIR/usr/bin/redis-server" ] || fail 'package removed'
      DESTDIR="$DESTDIR" bash deploy/uninstall-server.sh --yes --non-interactive --purge-data > "$TEST_ROOT/purge-$mode-$domain.log"
      [ ! -e "$DESTDIR$FLEET_PROXY_STATE_DIR" ] || fail 'purge retained sessions'
      same "$dropin" "$TEST_ROOT/dropin-$mode-$domain"
    )
    echo "PASS install/migrate/rerun/backup/uninstall: $mode $domain"
  done
done
if grep -v '^docker compose version$' "$CALLS" | grep -q .; then fail 'staging called a host service/package command'; fi
: > "$CALLS"

# Real package commands must never run here, even if consent is passed.
(
  with_redis_package_guard() { shift; "$@"; }
  detect_pkg_mgr() { echo apt; }
  apt-get() { printf 'apt-get %s\n' "$*" >> "$CALLS"; }
  NO_INSTALL=1 YES_INSTALL=1
  install_os_packages 0 redis-server redis-cli
) > "$TEST_ROOT/refusal.log" 2>&1 && fail '--no-install accepted missing Redis'
has "$TEST_ROOT/refusal.log" 'redis-server redis-tools'
has "$TEST_ROOT/refusal.log" 'no-install specified'
[ ! -s "$CALLS" ] || fail 'package refusal mutated host'
(
  with_redis_package_guard() { shift; "$@"; }
  detect_pkg_mgr() { echo apt; }
  apt-get() { printf 'apt-get %s\n' "$*" >> "$CALLS"; }
  # Values consumed by sourced/extracted installer and upgrade helpers.
  # shellcheck disable=SC2034
  NO_INSTALL=0 YES_INSTALL=1
  install_os_packages 0 redis-cli
)
has "$CALLS" 'install.*redis-tools'
! grep -q 'install.*redis-server' "$CALLS" || fail 'client install unnecessarily included installed server'
(
  with_redis_package_guard() { shift; "$@"; }
  detect_pkg_mgr() { echo apt; }
  apt-get() { return 7; }
  # Consumed by sourced package consent helper.
  # shellcheck disable=SC2034
  NO_INSTALL=0 YES_INSTALL=1
  if install_os_packages 0 redis-server; then fail 'package command failure swallowed'; fi
)
echo 'PASS package consent/refusal, targeted mapping and install failure propagation'

# Simulated package maintainer scripts invoke the real temporary policy guard,
# try to start/preset Redis, and can fail midway. No workstation paths are used.
for previous in fresh enabled masked symlink-policy; do
  for package_failure in 0 1; do
    (
      package_root="$TEST_ROOT/package-$previous-$package_failure"
      mkdir -p "$package_root/usr/sbin" "$package_root/etc/systemd/system/multi-user.target.wants"
      policy="$package_root/usr/sbin/policy-rc.d"
      printf 'unchanged active state\n' > "$package_root/vendor-active"
      if [ "$previous" != fresh ]; then
        cat > "$policy" <<POLICY
#!/bin/sh
printf '%s\n' "\$*" > "$package_root/delegated-args"
exit 42
POLICY
        chmod 0751 "$policy"
        cp -p "$policy" "$TEST_ROOT/policy-before"
      fi
      if [ "$previous" = symlink-policy ]; then
        mv "$policy" "$package_root/usr/sbin/operator-policy"
        ln -s operator-policy "$policy"
      fi
      if [ "$previous" = enabled ]; then
        ln -s /lib/systemd/system/redis-server.service "$package_root/etc/systemd/system/multi-user.target.wants/redis-server.service"
      elif [ "$previous" = masked ]; then
        ln -s /dev/null "$package_root/etc/systemd/system/redis-server.service"
      fi
      maintainer_fixture() {
        local package_root="$1" package_failure="$2" status=0
        [ "${SYSTEMD_OFFLINE:-}" = 1 ] || return 9
        "$package_root/usr/sbin/policy-rc.d" redis-server start || status=$?
        [ "$status" = 101 ] || return 8
        status=0
        "$package_root/usr/sbin/policy-rc.d" --quiet redis-server start || status=$?
        [ "$status" = 101 ] || return 8
        status=0
        "$package_root/usr/sbin/policy-rc.d" unrelated-service start || status=$?
        if [ "$previous" = fresh ]; then [ "$status" = 0 ] || return 7; else [ "$status" = 42 ] || return 7; fi
        status=0
        "$package_root/usr/sbin/policy-rc.d" --quiet unrelated-service start || status=$?
        if [ "$previous" = fresh ]; then
          [ "$status" = 0 ] || return 7
        else
          [ "$status" = 42 ] || return 7
          [ "$(cat "$package_root/delegated-args")" = '--quiet unrelated-service start' ] || return 6
        fi
        # Model package preset/alias side effects, including clobbering a mask.
        ln -sfn /lib/systemd/system/redis-server.service "$package_root/etc/systemd/system/redis-server.service"
        ln -sfn /lib/systemd/system/redis-server.service "$package_root/etc/systemd/system/multi-user.target.wants/redis-server.service"
        return "$package_failure"
      }
      if with_redis_package_guard "$package_root" maintainer_fixture "$package_root" "$package_failure"; then
        [ "$package_failure" = 0 ] || fail 'package failure swallowed'
      else
        [ "$package_failure" = 1 ] || fail 'guard/maintainer fixture failed'
      fi
      has "$package_root/vendor-active" 'unchanged active state'
      case "$previous" in
        fresh) [ ! -e "$policy" ] || fail 'temporary policy survived' ;;
        symlink-policy) [ "$(readlink "$policy")" = operator-policy ] || fail 'operator policy link changed' ;;
        *) same "$policy" "$TEST_ROOT/policy-before"; [ "$(stat -c %a "$policy")" = 751 ] || fail 'policy permissions changed' ;;
      esac
      if [ "$previous" = enabled ]; then
        [ "$(readlink "$package_root/etc/systemd/system/multi-user.target.wants/redis-server.service")" = /lib/systemd/system/redis-server.service ] || fail 'prior enablement lost'
      else
        [ ! -L "$package_root/etc/systemd/system/multi-user.target.wants/redis-server.service" ] || fail 'package auto-enabled vendor Redis'
      fi
      if [ "$previous" = masked ]; then
        [ "$(readlink "$package_root/etc/systemd/system/redis-server.service")" = /dev/null ] || fail 'operator mask changed'
      else
        [ ! -L "$package_root/etc/systemd/system/redis-server.service" ] || fail 'new vendor alias left behind'
      fi
    )
  done
done
echo 'PASS maintainer start/preset suppression and policy/enablement restoration, including package failures'

FLEET_PROXY_MODE=native
: > "$CALLS"
export EFFECTIVE_ENV='AUTHELIA_SESSION_REDIS_HOST=127.0.0.1 AUTHELIA_SESSION_REDIS_PORT=6379 AUTHELIA_SESSION_REDIS_DATABASE_INDEX=15'
start_proxy_redis || fail 'native start/readiness'
has "$CALLS" 'start fleet-redis.service'
has "$CALLS" 'redis-cli -h 127.0.0.1 -p 6379 -n 15 ping'
export OVERRIDE_DOWN=1
if start_proxy_redis; then fail 'unused socket hid unavailable effective override'; fi
export OVERRIDE_DOWN=0 REDIS_DOWN=1
if start_proxy_redis; then fail 'Redis readiness failure ignored'; fi
export REDIS_DOWN=0 START_FAIL=1
if start_proxy_redis; then fail 'service start failure ignored'; fi
export START_FAIL=0 EFFECTIVE_ENV=''
FLEET_PROXY_MODE=docker
start_proxy_redis || fail 'Docker start/readiness'
has "$CALLS" 'up -d --wait redis'
has "$CALLS" 'exec -T redis redis-cli -n 15 ping'
echo 'PASS Fleet readiness plus effective manual HOST/PORT/DB15 override failures'

# Exercise the actual upgrade library import, never the top-level live-host upgrader.
(
  eval "$(sed -n '/^source_installer_lib() {$/,/^}$/p' deploy/upgrade-server.sh)"
  # Values consumed by sourced/extracted installer and upgrade helpers.
  # shellcheck disable=SC2034
  STAGE_DIR="$TEST_ROOT/stage" UPGRADE_SCRIPT_DIR="$REPO_DIR/deploy" RESOLVED_TAG=local
  mkdir -p "$STAGE_DIR"
  BIN_DIR=/tmp/fixture-binaries TOKEN=fixture-token NON_INTERACTIVE=1
  ANSWERS_FILE=/tmp/fixture-answers TMP_DIR="$TEST_ROOT/upgrade-tmp" NO_INSTALL=1
  SKIP_PROXY=1 FORCE=1 YES=1 TARGET_VERSION=fixture
  cleanup() { echo upgrade-cleanup; }
  source_installer_lib
  [ "$BIN_DIR:$TOKEN:$NON_INTERACTIVE:$ANSWERS_FILE:$TMP_DIR:$NO_INSTALL:$SKIP_PROXY:$FORCE:$YES:$TARGET_VERSION" = "/tmp/fixture-binaries:fixture-token:1:/tmp/fixture-answers:$TEST_ROOT/upgrade-tmp:1:1:1:1:fixture" ] || fail 'library import destroyed upgrade state'
  [ "$(cleanup)" = upgrade-cleanup ] || fail 'library import replaced cleanup'
)
bash deploy/upgrade-server.sh --help > "$TEST_ROOT/upgrade-help" 2> "$TEST_ROOT/upgrade-help.err"
[ ! -s "$TEST_ROOT/upgrade-help.err" ] || fail 'executable upgrade header'
has "$TEST_ROOT/upgrade-help" '\-\-no-install'
# Order checks supplement runtime helper fixtures; no absolute-path upgrader is executed.
python3 - <<'PY'
from pathlib import Path
s=Path('deploy/upgrade-server.sh').read_text()
p=s[s.index('# Converge proxy configs,'):]
assert p.index('backup_proxy_redis') < p.index('prepare_redis_state') < p.index('migrate_proxy_redis') < p.index('start_proxy_redis')
assert 'if [ "$SKIP_PROXY" -eq 0 ]; then' in p
assert 'trap \'rollback "command failed at line $LINENO"\' ERR' in s
assert 'remove_managed_redis_container' in s
assert 'put_file 0644 "$TMP_DIR/Caddyfile" "$FLEET_PROXY_DIR/Caddyfile"' in p
PY
echo 'PASS upgrade import/cleanup/help, skip gate, rollback wiring and convergence ordering'

# Rollback removes newly introduced config/unit but preserves data and manual overrides.
(
  # Values consumed by sourced/extracted installer and upgrade helpers.
  # shellcheck disable=SC2034
  DESTDIR="$TEST_ROOT/new-rollback" FLEET_PROXY_MODE=native BACKUP_DIR="$TEST_ROOT/new-backup"
  mkdir -p "$DESTDIR$FLEET_PROXY_DIR" "$DESTDIR/etc/systemd/system"
  backup_proxy_redis
  prepare_redis_state
  render_redis_service > "$DESTDIR/etc/systemd/system/fleet-redis.service"
  printf 'new session data\n' > "$DESTDIR$FLEET_PROXY_STATE_DIR/redis/appendonly.aof"
  restore_proxy_redis
  [ ! -e "$DESTDIR/etc/systemd/system/fleet-redis.service" ] || fail 'new unit left after rollback'
  [ ! -e "$DESTDIR$FLEET_PROXY_DIR/redis.conf" ] || fail 'new config left after rollback'
  has "$DESTDIR$FLEET_PROXY_STATE_DIR/redis/appendonly.aof" 'new session data'
  # Consumed by sourced restore_proxy_redis.
  # shellcheck disable=SC2034
  REDIS_UNIT_EXISTED=1 REDIS_CONF_EXISTED=1
  mkdir -p "$BACKUP_DIR/systemd" "$BACKUP_DIR/proxy"
  printf 'backup unit\n' > "$BACKUP_DIR/systemd/fleet-redis.service"
  printf 'backup conf\n' > "$BACKUP_DIR/proxy/redis.conf"
  cp() { return 1; }
  if restore_proxy_redis; then fail 'rollback copy failure hidden'; fi
  printf 'authelia recovery\n' > "$BACKUP_DIR/systemd/fleet-authelia.service"
  printf 'caddy recovery\n' > "$BACKUP_DIR/systemd/fleet-caddy.service"
  cp() {
    printf 'restore %s\n' "$*" >> "$TEST_ROOT/restore-calls"
    case "$*" in *fleet-redis.service*|*fleet-authelia.service*) return 1 ;; esac
    command cp "$@"
  }
  if restore_systemd_units; then fail 'common unit restore failure hidden'; fi
  ! grep -q 'fleet-redis.service' "$TEST_ROOT/restore-calls" || fail 'common loop retried failed Redis unit copy'
  has "$DESTDIR/etc/systemd/system/fleet-caddy.service" 'caddy recovery'
)
echo 'PASS new-resource rollback retains Redis data'

# Refuse custom session stores before either live YAML is replaced. Preserve
# custom Compose services/dependencies while migrating an old memory config.
(
  # Consumed by sourced renderers and migration helpers.
  # shellcheck disable=SC2034
  DESTDIR="$TEST_ROOT/custom" FLEET_PROXY_MODE=docker FLEET_DOMAIN_MODE=single
  # Values consumed by sourced renderers.
  # shellcheck disable=SC2034
  FLEET_PANEL_DOMAIN=fleet.example.test FLEET_AUTH_DOMAIN=auth.fleet.example.test
  mkdir -p "$DESTDIR$FLEET_PROXY_DIR/authelia"
  cfg="$DESTDIR$FLEET_PROXY_DIR/authelia/configuration.yml"
  compose="$DESTDIR$FLEET_PROXY_DIR/compose.yml"
  render_authelia_config > "$cfg"
  render_compose_yml > "$compose"
  for custom in "    password: 'fixture-only'" "    host: 'operator-redis'" "    tls: {server_name: 'operator-redis'}"; do
    render_authelia_config > "$cfg"
    # Extra Redis fields, including duplicate endpoint keys, must fail safely.
    sed "/^  redis:/a\\$custom" "$cfg" > "$cfg.custom"
    mv "$cfg.custom" "$cfg"
    cp "$cfg" "$TEST_ROOT/custom-before"
    cp "$compose" "$TEST_ROOT/compose-before"
    if migrate_proxy_redis 2> "$TEST_ROOT/custom-error"; then fail 'silently erased custom Redis YAML'; fi
    same "$cfg" "$TEST_ROOT/custom-before"
    same "$compose" "$TEST_ROOT/compose-before"
  done
  printf 'session:\n  name: fleet_session\n' > "$cfg"
  cat > "$compose" <<'YAML'
name: fleet-proxy
services:
  authelia:
    image: authelia/authelia:4.39.27
    depends_on:
      - operator-db
    environment:
      OPERATOR_CUSTOM: retained
  operator-db:
    image: custom-image
x-fixture: retained
YAML
  migrate_proxy_redis
  has "$compose" 'operator-db:'
  has "$compose" 'condition: service_started'
  has "$compose" 'OPERATOR_CUSTOM: retained'
  has "$compose" 'x-fixture: retained'
  cp "$compose" "$TEST_ROOT/deps-once"
  migrate_proxy_redis
  same "$compose" "$TEST_ROOT/deps-once"
  printf 'session: {name: fleet_session}\n' > "$cfg"
  cp "$cfg" "$TEST_ROOT/flow-before"
  if migrate_proxy_redis 2> "$TEST_ROOT/flow-error"; then fail 'accepted flow-style session'; fi
  same "$cfg" "$TEST_ROOT/flow-before"
  printf 'session:\n    name: fleet_session\n    expiration: 8h\n    cookies:\n        - domain: fleet.example.test\n' > "$cfg"
  cp "$cfg" "$TEST_ROOT/four-space-before"
  cp "$compose" "$TEST_ROOT/four-space-compose-before"
  if migrate_proxy_redis 2> "$TEST_ROOT/four-space-error"; then fail 'accepted unsupported four-space session mapping'; fi
  same "$cfg" "$TEST_ROOT/four-space-before"
  same "$compose" "$TEST_ROOT/four-space-compose-before"
  printf 'session:\n  name: fleet_session\n' > "$cfg"
  printf 'services:\n  redis:\n    image: operator-owned-redis\n  authelia:\n    image: authelia/authelia:4.39.27\n' > "$compose"
  cp "$cfg" "$TEST_ROOT/collision-config-before"
  cp "$compose" "$TEST_ROOT/collision-compose-before"
  cp "$CALLS" "$TEST_ROOT/collision-calls-before"
  if migrate_proxy_redis 2> "$TEST_ROOT/collision-error"; then fail 'accepted unowned redis service collision'; fi
  same "$cfg" "$TEST_ROOT/collision-config-before"
  same "$compose" "$TEST_ROOT/collision-compose-before"
  # Even an erroneously set convergence flag cannot remove an unmarked service.
  # Read by sourced remove_managed_redis_container.
  # shellcheck disable=SC2034
  REDIS_DOCKER_TOUCHED=1
  remove_managed_redis_container
  same "$CALLS" "$TEST_ROOT/collision-calls-before"
  render_compose_yml > "$compose"
  # shellcheck disable=SC2034
  REDIS_DOCKER_TOUCHED=0
  remove_managed_redis_container
  same "$CALLS" "$TEST_ROOT/collision-calls-before"
  # shellcheck disable=SC2034
  REDIS_DOCKER_TOUCHED=1
  remove_managed_redis_container
  has "$CALLS" 'rm -sf redis'
  # A configuration-write failure must propagate to the upgrader's rollback.
  put_file() { return 1; }
  # Consumed by sourced prepare_redis_state.
  # shellcheck disable=SC2034
  FLEET_PROXY_MODE=native
  if prepare_redis_state; then fail 'Redis config write failure ignored'; fi
)
echo 'PASS custom Redis/flow-YAML refusal, custom Compose dependencies and helper-write failure'

bash -n deploy/install-server.sh deploy/upgrade-server.sh deploy/uninstall-server.sh scripts/test-redis-auth.sh
if command -v shellcheck >/dev/null 2>&1; then
  shellcheck deploy/install-server.sh deploy/upgrade-server.sh deploy/uninstall-server.sh scripts/test-redis-auth.sh
else
  echo 'SKIP local ShellCheck: binary unavailable (supervisor may use cached Docker image)'
fi
echo 'SKIP real Redis/Caddy/Authelia login here: staging and command fixtures only; supervisor performs isolated Docker runtime smoke'
echo 'PASS Redis deployment fixture suite'
