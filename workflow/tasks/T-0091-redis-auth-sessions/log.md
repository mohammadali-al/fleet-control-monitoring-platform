# T-0091 doer log

2026-11-29 — Implemented in the assigned isolated worktree on `task/T-0091`.
`scripts/wf start T-0091` succeeded after a sandbox-only escalation for shared
Git configuration. No hook refusal occurred. No live install, service operation,
production data access, merge, push, tag, task-state edit or generated-file edit.

Changes:

- Native Redis uses OS server/client packages, Fleet's own `fleet-redis.service`
  as `fleet-proxy`, a private mode-0700 Unix socket, TCP disabled, DB15 and AOF/RDB
  persistence. Redis state ownership precedes service start; Authelia requires
  the ready service. Docker uses `redis:7.4.12-alpine`, a persistent data bind,
  health dependency, no published Redis port and the official image's own UID.
- Install/re-run and upgrade migrate live session/Compose YAML while retaining
  unrelated customization, users, TOTP, secrets and certificates. Custom Redis
  YAML, unowned Compose `redis` services and unsupported mapping indentation
  (including the reproduced four-space session case) fail before either live
  YAML replacement. Existing Caddy route convergence, including Grafana, remains.
- Installer import preserves upgrade flags, binary/temp/answers paths and the
  original cleanup function. Upgrade honors package consent/refusal, `--force`
  and `--skip-proxy`. It backs up only Fleet Redis state/config/units, retains
  live Redis data on rollback, removes new Fleet resources and continues other
  recovery after Redis restoration failure, reporting incomplete rollback.
  Container removal requires both successful managed convergence and the live
  Fleet service marker. Shared localhost Redis is never snapshotted/restored.
- Operator drop-ins are untouched, including the effective localhost:6379 DB15
  override. Readiness checks the effective HOST/PORT/DATABASE_INDEX endpoint as
  well as Fleet's own store. Uninstall removes Fleet-owned Redis config/unit,
  preserves state unless explicitly purged, and leaves packages/vendor services
  and operator drop-ins alone.
- Redis package installation temporarily blocks maintainer Redis service actions
  through a restored/delegating `policy-rc.d` and `SYSTEMD_OFFLINE=1`. Prior Redis
  enablement, aliases and masks are restored on package success/failure without
  start/stop/enable/disable of the vendor service. Nonstandard package hooks that
  bypass these service-manager policies are outside the demonstrated evidence.
  Root/deployment README, requirements and Authelia/Compose references agree.

Verification performed by the doer:

- `scripts/test-redis-auth.sh`: passed. Real staged install/re-run/uninstall for
  native/Docker and single/two-domain combinations; preservation hashes, package
  refusal/consent and failure propagation; synthetic maintainer start/preset
  suppression with fresh/enabled/masked states and regular/symlink policies;
  effective manual endpoint failure; backup/restore and new-resource cleanup;
  custom Redis/indentation/name-collision refusal and owned-container removal;
  helper write/copy failures (common unit recovery skips the already-handled Redis
  unit and continues after other copy failures); optional `--quiet` policy matching
  with verbatim delegation; actual upgrade helper import/cleanup and `--help`.
  No top-level absolute-path upgrader or real package transaction runs in this
  committed fixture suite; its order assertions supplement helper execution.
- `bash -n` on changed shell scripts: passed. Docker ShellCheck v0.11.0 with
  `--severity=warning`: passed (read-only mount, networking disabled). Local
  Redis/Caddy/ShellCheck executables were absent.
- `env GOCACHE=/tmp/T-0091-go-cache scripts/build.sh`: passed for server, agent
  and all four cross-platform agents. Go emitted read-only module stat-cache
  warnings under `/home/bierellow/go/pkg/mod`, without failing the build.
- Server tests first failed because the sandbox forbids test sockets. Two
  escalated runs of `env GOCACHE=/tmp/T-0091-go-cache scripts/test.sh server`
  passed every package except `internal/fleet`: `TestDiskStateDispatch` received
  an online event with empty Disk.Status instead of `warn` at fleet_test.go:642.
  No Go/application files changed; the cause of that existing-test failure is
  not established here. Whole-suite trial merge remains the supervisor's check.

Additional evidence reported by the supervisor in this conversation:

- Actual password/TOTP/Caddy forward-auth with generated Docker configurations
  and native Unix-socket session configurations passed authenticated polling
  every 15 seconds for 120 seconds, plus Authelia/Redis restart persistence and
  persisted DB15 sessions, using isolated containers.
- The actual top-level upgrader passed in disposable Ubuntu 26.04 with synthetic
  binaries/systemctl/curl: native migration, repeat upgrade, CA/TOTP/drop-in/custom
  YAML preservation, Grafana routes, health/start-failure rollback and skip-proxy.
  This executes real shell/filesystem flow, not a real systemd daemon.
- An actual Redis server/tools package transaction using this package guard
  passed inside disposable Ubuntu: original policy bytes and mode 0750 restored;
  vendor Redis did not start. This is supervisor evidence, not a doer host install
  or proof of all supported distributions' maintainer behavior.

No doer background processes remain. Retained task caches/logs are disposable.

wf: {task: T-0091, branch: task/T-0091, deployment: passed, build: passed, server: "TestDiskStateDispatch failed twice after socket escalation", left: [/tmp/T-0091-go-cache, /tmp/T-0091-fixture-trace.log, /tmp/T-0091-deployment.log]}


2026-11-29 — Bookkeeping correction. Implementation commit:
`d7ced234eee3af9ab474596af419f0561f80fe85`. Deployment fixtures, build, syntax
and warning-level ShellCheck passed; supervisor reran the final deployment suite
successfully and inspected the final P2 fixes. Server tests failed twice at the
reproduced baseline `TestDiskStateDispatch` race; T-0092 is independently fixing
that race. No tests were rerun for this log-only append. No doer processes remain;
the Go build cache and two disposable logs listed below still exist. No code changes.

<!-- wf: commits=d7ced234eee3af9ab474596af419f0561f80fe85 left=/tmp/T-0091-go-cache,/tmp/T-0091-fixture-trace.log,/tmp/T-0091-deployment.log tests=server:fail,redis-auth:pass,build:pass,syntax:pass,shellcheck:pass blocked=no -->
