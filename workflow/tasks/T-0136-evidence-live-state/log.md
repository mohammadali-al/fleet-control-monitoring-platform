## Doer entry

Migrated the Evidence page onto the T-0133/T-0141 live-state pipeline (`useLiveState` / `liveStore` over `/ws/events?live=1` and `/api/live/{stream}`) using three streams (`evidence.sync`, `evidence.sessions`, `evidence.manifest`), while keeping the existing HTTP endpoints (`/api/evidence/sessions`, `/api/evidence/sync`, `/api/evidence/manifest/{machine}`, `/api/evidence/pull`, `/api/evidence/sessions/{machine}/{session}/records`, `/api/evidence/export`) intact for legacy clients and explicit downloads.

### Backend (`internal/evidence`, `internal/fleet`, `internal/panel`)
- **`internal/evidence/archive.go`, `sync.go`, `binary_sync.go`**:
  - Added `Archive.OnDiskChange` and state/rounded-percent change tracking in `Guard()` so `CheckIntake()` and the central disk sampler emit changes only on actual disk pressure transitions (`ok`/`warn`/`paused` or integer percent change).
  - Exposed `SyncerConfig.OnPushAccept` (called synchronously when an idle-push offer is accepted, returning a completion callback invoked for every accepted path including `TypeEvInventory`, `syncFrom`, and `BinaryPending: true` delegating to `s.pull(ctx)`). Kept `OnPush` intact.
  - Updated `binary_sync.go` so committed `.fev` segment objects (`Kind == 1`) notify `Archive.changed(machine, "")` (covering multi-session shared segments and manifest updates as each object becomes visible).
- **`internal/fleet/observe.go`, `internal/fleet/fleet.go`**:
  - Added `EventEvidenceSync`, `EventArchiveDisk`, `EventMachineConnection`, and `EventCommandMeta` bus dirty kinds.
  - Wired `o.Archive.OnDiskChange` and a central archive disk sampler goroutine in `startObserveLoops` (`ObserveOptions.DiskSampleInterval`, default `30s`, cleanly stopped on `ctx.Done()`).
  - Tied `PullEvidence`, `startPushSync`, and `finishSync` transitions to monotonic per-machine transfer tokens (`syncTokens[machine]`) so late completion callbacks cannot overwrite a newer pull.
  - Emitted `EventMachineConnection` only on worker/machine link/membership transitions (`reconcile`, `poll`, `PublishMachine`, `Onboard`, `Reprovision`, `Remove`), and `EventCommandMeta` (`<machine>/<session>`) in `SetOnCommit` (for non-chunk events) and `remember` eviction so ordinary resource telemetry and stdout/stderr chunks never trigger archive scans.
- **`internal/panel/live_evidence.go`, `internal/panel/live.go` (minimal outside-touches edit)**:
  - Registered `evidence.sync`, `evidence.sessions` (scoped by normalized `kind`, `machine`, `q`), and `evidence.manifest` (scoped by `machine`) sharing a per-server `evidenceIndex` cache (`DirtySubscription` on `EventArchiveChanged`, `EventCommandMeta`, `EventMachineConnection`, `EventMachineRemoved`).
  - `evidence.sync` keys workers by `m.ID` and carries `meta.disk`, avoiding per-worker directory scans on disk-only or single-worker changes.
  - `evidence.sessions` keys rows by `<machine>/<session>`, shares `evidenceIndex` across equivalent and filtered scopes, applies `EventCommandMeta` to affected archived session rows only, distinguishes `503 source_unavailable` vs `200` empty results, and supports revision-consistent `liveCut` paging (`livePageItems = 128`) without packet decoding.
  - `evidence.manifest` keys segments by `file`, distinguishes `503 source_unavailable` (archive unavailable), `404 scope_unavailable` (unknown machine / corrupt manifest), and `200` empty results (registered worker with no archived segments).
  - Minimal edit outside `touches`: added a 6-line `"*"` wildcard check in `internal/panel/live.go:liveProjection.sync` so `Archive.Commit` / `Restored` invalidations compute immediate `Removals` as well as `Upserts` (aligning with `live_watchdog.go`).

### Frontend (`web/src`)
- **`web/src/lib/evidenceLive.js`**: Registered `evidence.sync`, `evidence.sessions`, and `evidence.manifest` adapters onto `liveAdapters` with canonical scope normalization, Go-matching sorting, per-topic legacy HTTP adapters, and shared `reconcileEvidenceTopic` helper.
- **`web/src/hooks/useEvidence.js` & `web/src/pages/EvidencePage.jsx`**:
  - Migrated `EvidencePage` onto `useLiveState` via `useEvidence`, preserving the 250 ms search input debounce (`#e-q`), immediate `#e-m` / `#e-k` scope changes, open session detail kept current by row identity (`${machine}/${session}`), pull controls/feedback, and explicit exports.
  - Removed the 2 s pull polling, cascading sessions/manifest refreshes, and broad `/ws/events` 250 ms debounce on the supported live path; retained per-topic legacy fallbacks only when a topic negotiates in legacy mode.
  - Routed both Sync-tab activation and post-pull reconciliation through `reconcileEvidenceTopic`, skipping redundant GETs when live push has already delivered a ready/updated view.
  - Rebuilt `web/assets/dist/app.js` via `npm --prefix web run build`.

## Verification

- `npm --prefix web install` and `npm --prefix web run build` passed (`assets/dist/app.js` 686.4kb, `assets/dist/app.css` 48.2kb).
- `node --test web/src/lib/*.test.mjs` passed 46/46 tests (including 5 new suites in `web/src/lib/evidenceLive.test.mjs` covering canonical filter/manifest cache keys, independent per-topic live vs legacy negotiation, `A -> B -> A` late response/error fencing for sessions & manifests, 160-item paged snapshot assembly with zero omissions, and `reconcileEvidenceTopic` Sync-tab/post-pull behavior).
- `go test -race -v -run "TestEvidenceLive|TestLateSyncCallback|TestArchiveOnDiskChange|TestSyncerOnPushAccept|TestFleetLateSyncCallback|TestEvidenceIndex" ./internal/evidence/... ./internal/fleet/... ./internal/panel/...` passed 15/15 tests with 0 races (covering initial/reconnect snapshots, 503/404/200 distinctions, pull/idle-push/SHA-256 rejection/partial commit, `BinaryPending` & `TypeEvInventory` push callbacks, late callback fencing, binary + legacy unsupported metadata without packet decode, backup import & partial restore, central/intake disk pause & recovery, command metadata filtering upserts/removals, telemetry & unrelated command exit isolation, 160-session/manifest paging, and shared `evidenceIndex` cache reuse).
- `scripts/test.sh server` passed across all server packages.

<!-- wf: commits=HEAD left=- tests=server:pass,evidence-race:15/15,web-unit:46/46,build:pass blocked=no -->
