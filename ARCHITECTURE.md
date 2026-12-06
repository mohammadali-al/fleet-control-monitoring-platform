# Architecture & Structure Map

Current, line-by-line map of what each part of this project is and how the important pipelines behave.
In-repo companion to the master `Architecture.md` (parent dir, untracked) — that one is chapter-level
narrative; this one tracks the *actual code structure* as it stands.

## Conventions
- **Format:** `path — one sharp line`. Purpose and behavior, not implementation detail.
- **Sharp, not thin:** enough to know what a unit does and why it exists; no tutorials, no restating code.
- **One source of truth per fact:** if it's obvious from the path/name, don't repeat it.
- **Granularity:** packages get one line each; the two core packages (`internal/fleet`, `internal/panel`)
  and all of `web/src` get per-file lines; everything else stays at package/dir level.
- **Pipelines & behaviors:** cross-cutting flows (push, update, enroll, evidence…) live under
  “Key pipelines”, each a few bullets — the contract, not the call graph.
- **Keep current:** update the relevant line(s) in the same change that alters a structure, pipeline, or
  behavior. Delete lines for removed code. Stale > missing is false — fix or drop.
- **Module:** `github.com/mohammadali-al/fleet-control-monitoring-platform`. Panel on `:6789`.

---

## Binaries — `cmd/`
- `cmd/fleet-server` — the main server: owns the fleet, panel (`:6789`), enrollment, monitor/evidence sinks.
- `cmd/fleet-agent` — the worker/monitor agent runtime deployed to machines.

## Backend packages — `internal/`
| Package | Purpose |
|---|---|
| `agent` | Worker-agent runtime: dials the server, runs commands, self-update/rollback, monitor + watchdog wire. |
| `backup` | Replicates the main server's data to a storage-only backup target; diff + restore. |
| `baseline` | Global library of reusable command templates (PLAN › Baseline items). |
| `capture` | Worker-agent evidence-capture subsystem. |
| `channel` | Persistent mTLS WebSocket between main server and agents (envelope, dial, chunked transfers). |
| `config` | Loads fleet-server and fleet-agent configuration. |
| `enroll` | Token enrollment (SSH-free): tokens, enrolled-machines API, binary update server (`serveUpdateAgent`, `FileSHA256`). |
| `evidence` | Moves captured evidence from agents to the main server (sync, sessions, manifest, archive). |
| `evidenceformat` | Standalone FEV 1.0 evidence codec. |
| `evidencestore` | Opaque evidence publication/storage. |
| `exec` | Command-execution layer: worker-agent Executor + the command `queue`. |
| `fleet` | **Core.** Main server's live view of machines: owns the Bus, update dispatch, monitor/watchdog/project/series state, reconciliation. |
| `logging` | Process-wide `log/slog` setup. |
| `maneuver` | Reusable Maneuver definitions (named timeline of steps). |
| `migrate` | Versioned, idempotent on-disk data migrations. |
| `monitor` | Server side of monitor data: probe config/jobs, samples, assignments. |
| `onboard` | Brings a new machine online over SSH. |
| `panel` | **Core.** Operator web front-end on `:6789`: HTTP API + WebSockets + static SPA. |
| `pastebin` | Single shared scratch pad behind the panel. |
| `pki` | Internal certificate authority + TLS material. |
| `probe` | Monitor-agent probe engine (HTTP/TCP probes). |
| `project` | Persists projects, their tests, and the system-wide active lock. |
| `registry` | Machine registry: durable identity of each machine. |
| `report` | Builds per-test self-contained interactive HTML reports. |
| `version` | Build metadata (overridden at build time). |
| `watchdog` | Agent-side load-safety net (policy + events). |

### `internal/fleet` — key files
- `fleet.go` — the Fleet manager: machine state, command queue positions, publication, bounded output.
- `bus.go` — the push Bus: per-subscriber buffered fan-out, drop-on-lag.
- `open.go` — `UpdateBaseURL` etc.; decides HTTP vs channel for transfers.
- `update.go` — agent update dispatch: `UpdateAgent`, `UpdateOutdated` (Update-all), `AgentUpdateState`, stall timeout, cancel.
- `reboot.go` — reboot/service-control dispatch.
- `watchdog.go` / `policystore.go` — persisted watchdog state + effective policy.
- `monitor_*` / `monhealth.go` — monitor ack/health.
- `series.go` — monitor time-series buffers.
- `observe.go` — read-model/observation projections feeding the panel.
- `project.go` / `maneuver.go` — project & maneuver server state.
- `agentdial.go` — agent connection handling.

### `internal/panel` — key files
- `server.go` — HTTP server wiring + `s.static` SPA serving (go:embed; no cache headers).
- `api.go` — REST API surface (`/api/...`).
- `ws.go` — panel WebSockets: `/ws/events` (+ `/ws/monitor`, `/ws/watchdog`, `/ws/shell`), legacy frame mapping.
- `machines.go` — machine list/detail, update (`:104`), cancel (`:121`), bulk (15s deadline).
- `monitor.go` / `monitor_stall.go` — monitor live/config endpoints + stall handling.
- `watchdog.go` · `evidence.go` · `backup.go` · `project.go` · `maneuver.go` · `baseline.go` · `pastebin.go` · `report.go` — per-feature panel handlers.
- `publicip.go` · `templates.go` — helpers + served HTML templates.

## Frontend — `web/`
- `web/embed.go` — `//go:embed` of `styleguide.html assets dist/index.html` (how the SPA ships).
- `web/build.mjs` — esbuild build (`npm run build` → `web/assets/dist/app.js`). **No CI rebuild — rebuild+commit the bundle on any frontend change.**
- `web/assets/dist/app.js` — the served, minified bundle (tracked artifact).

### `web/src`
- `App.jsx` · `main.jsx` · `routes.js` — shell, mount, routing.
- **`lib/`**: `events.jsx` (single `/ws/events` socket, `useEvents`, hello resync) · `api.js` (fetch wrapper) · `fmt.js` · `title.js` · `theme.jsx` · `toast.jsx` · `chartjs.js`/`monitorChart.js`/`xterm.js` (vendor glue).
- **`hooks/`**: `useMachines.js` (push-first machine list: bootstrap + hello-recovery + 30s safety poll + per-id sequence/supersession merge) · `useMachineDetails.js` (drawer, same pattern) · `useMonitor.js` · `useMonitorHistory.js` · `useProjects.js` · `useManeuver.js` · `useBaseline.js` · `useCommandShots.js` · `usePastebin.js`.
- **`pages/`**: `MachinesPage` · `MonitorPage` · `WatchdogPage` · `EvidencePage` · `BackupPage` · `CommandsPage` · `TerminalPage` · `ProjectsPage` · `BaselinePage` · `ManeuverPage` · `PastebinPage`.

## Ops & meta
- `deploy/` — `install-server.sh` / `upgrade-server.sh` / `uninstall-server.sh`, `systemd/`, `proxy/` (Caddy), `authelia/` (auth), `grafana/`, plus `README`/`CHEATSHEET`/`REQUIREMENTS`.
- `scripts/` — `build.sh` · `build-agents.sh` · `test.sh` · `wf` (supervisor-doer workflow CLI).
- `workflow/` — `tasks/T-XXXX/` (briefs + logs), `design/` (per-topic design docs), `generated/STATUS.md` (auto).
- `pki`/`security/`, `data/` (runtime state), `launchkill-sim/` (test harness).

---

## Key pipelines
> Short contracts for the cross-cutting flows. Grow this as behaviors change.

### Live machine state (push-first) — shipped
- Server publishes `machine` upserts + `machine_removed` tombstones on the `fleet.Bus` → `/ws/events`.
- Client `useMachines`/`useMachineDetails`: bootstrap GET, recovery GET on `hello` (re)connect, one ~30s
  safety poll; per-id sequence + request supersession so stale GETs never overwrite fresher pushes.
- Status: machine list, detail drawer, and token-enrolled table are push-first. **Other pages still poll**
  (see the general live-state redesign, tasks T-0133–T-0140).

### Agent update — current + under redesign
- Dispatch in `fleet/update.go` (`UpdateAgent`, `UpdateOutdated`), binary via `enroll` HTTP or `channel`
  chunks; agent applies in `agent/update.go` (download → restart → rollback). 5-min stall timeout.
- Redesign (tasks T-0124–T-0132): coexistence deploy, durable bounded scheduler, independent agent
  install/rollback, v2 protocol, auto-update of verified-idle agents with live UI.
