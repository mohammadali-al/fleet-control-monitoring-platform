---
id: T-0102
title: evidence-pull-carries-session-and-command
state: review           # draft | ready | running | blocked | review | changes | merged | closed
touches: [internal/evidence/sync.go, internal/evidence/manifest.go, internal/channel/envelope.go, internal/evidence/archive.go, internal/evidence/export.go]
tests: [agent, server]
after: [T-0100]
shares: {}
model: {claude: "sonnet high"}
operator_check: "When the main server pulls a worker's evidence, it now also receives the per-session records T-0100 writes (command, user/host/mode, ids, target, agent-clock times, counts, ordered segment hashes, session-root hash) and stores them in its archive. A JSON or CSV export of a session then SHOWS the command that produced it (previously blank), and a PCAPNG export carries the session_id in its Section Header Block. No raw packets are needed to answer 'which command produced this capture'."
---

## Why

T-0100 makes each **worker** write a durable per-session record (command + metadata) beside its evidence, but
that record does **not** reach the main server: the pull protocol transfers only the segment list and segment
bytes — `internal/evidence/sync.go:230` ("Only segments listed in the manifest are served, and only up to the
manifest's byte count"), driven by a `ManifestMsg` that is a list of `SegmentEntry` (`:190`). So a pulled
archive, and every JSON/CSV/PCAPNG export, still cannot say *which command* produced the packets (the
long-standing "JSON export has no command" gap). This task carries the T-0100 session records through the pull
into the server archive and surfaces the command in exports. It completes the **self-describing archive** goal
(design `workflow/design/evidence-timeline-and-prune.md` §2, §6).

## What to build

**Backend (evidence sync protocol + server archive + export). No frontend.**

1. **Carry session records in the pull.** Extend the evidence manifest exchange so the agent also sends its
   per-session records (the `SessionManifest` values T-0100 persists in the machine evidence dir) alongside the
   `SegmentEntry` list. Add a field to `ManifestMsg` (`internal/evidence/sync.go`, sent via
   `channel.TypeEvManifest`, `internal/channel/envelope.go`) for the session records; keep it **backward-
   tolerant** (older agents omit it → server simply has no session records for them; older servers ignore it).
   Do not change how segments themselves are requested/streamed.

2. **Persist them in the server archive.** On pull, write the received session records into the server archive
   (`<data-dir>/archive/<machine>/`, `evidence.Archive`, `internal/evidence/archive.go`) as the durable Tier-0
   layer — the same shape T-0100 wrote on the agent, so the two are reconcilable. Idempotent: re-pulling the
   same session overwrites/merges to an identical record (verify by session-root hash). This record is **never
   pruned** (it outlives the segments).

3. **Make export carry the command.**
   - `ExportJSON` (`internal/evidence/export.go:171`) and `ExportCSV` (`:146`, header `:139`): include the
     **command** (and `session_id`, already present on records) for each exported record/session, looked up from
     the archived session records by `session_id`. Add the column without breaking the existing schema
     (document the addition).
   - `ExportPCAPNG` (`internal/evidence/export.go:218`): write the **`session_id`** (and the command if it
     fits) into the pcapng **Section Header Block comment** so the exported capture is self-identifying in
     Wireshark.

4. **Reconcile.** When the server has both the session record and the segments, it can validate the
   session-root hash against the pulled segments (reuse T-0100's reconciliation helper). A mismatch is logged,
   not silently accepted.

## Out of scope

- Writing the session record on the agent, `SegmentEntry.session_id`, the `SessionManifest` shape and the
  reconciliation helper — all **T-0100** (this task consumes them).
- Pruning/migration/cold-storage, crypto-shred (T-0103+).
- The measured clock offset / server-receive time VALUES (leave the fields; populating them is correlation
  work) — though the server MAY fill `server_time` with its receive time if trivial; do not invent an offset.
- Resource stats, VictoriaMetrics, panel, Grafana.

## Done means

- A pull transfers the agent's session records; the server archive holds them under
  `<data-dir>/archive/<machine>/`; re-pull is idempotent.
- `ExportJSON`/`ExportCSV` show the command for a session; `ExportPCAPNG` writes `session_id` into the SHB.
- Back-compat: an older agent (no session records) still pulls fine; an older server ignores the new field.
- `scripts/test.sh agent` and `scripts/test.sh server` pass; new tests cover: manifest exchange round-trips the
  session records, server persists + reconciles them, command appears in JSON/CSV export, SHB carries
  `session_id`, and the back-compat (missing field) path. `scripts/build.sh` reproducible. No real data dirs
  (D-0002) — fixtures only.

## Facts this brief relies on

- Pull transfers segments-by-manifest only: `internal/evidence/sync.go:230` (serve note), `ManifestMsg` +
  `sendManifest` `:185-190`, request/reply flow `:112-114`, `:413-419`; `channel.TypeEvManifest` /
  `TypeEvManifestReq` dispatch `:380-397`.
- `SegmentEntry` (now with `session_id` from T-0100): `internal/capture/manifest.go:24`.
- Server archive: `evidence.Archive`, `ArchiveDir = "archive"` (`internal/evidence/archive.go:20`), root
  `filepath.Join(dataDir, ArchiveDir)` (`:95`); opened via `evidence.OpenArchive` (`internal/fleet/observe.go:67`).
- Exports lacking command: `internal/evidence/export.go:146` (`ExportCSV`, header `:139`), `:171` (`ExportJSON`,
  `flatRecord` `:133`), `:218` (`ExportPCAPNG`). `Selector` session/time filters `:25`, `hasSession` `:53`.
- Channel envelope for manifest message: `internal/channel/envelope.go` (`ManifestMsg`, `TypeEvManifest`).
- T-0100 writes the agent-side `SessionManifest` (command/ids/target/times/counts/ordered hashes/session-root
  hash) in the machine evidence dir — this task carries + persists + exports it.

## Notes for the doer

- 2026-12-04 supervisor re-audit: `ManifestMsg` is actually declared in
  `internal/evidence/manifest.go:30`; that file is included in touches. The older
  envelope-location references below describe dispatch, not a second payload type.
  See this task's `audit.md` and `workflow/design/binary-evidence-execution.md`.
  Build on the reviewed T-0103 branch to keep the later dependency stack merge-free.
- **Depends on T-0100** (must be merged first; `after: [T-0100]`). Build on its `SessionManifest` type and
  reconciliation helper — do not redefine them.
- Keep the protocol change **additive and backward-tolerant** in both directions; a mixed-version fleet must
  keep pulling.
- The durable session record is **Tier-0, never pruned** — it must remain after segments are migrated/deleted.
- Read `workflow/rules/enforced.md` and `AGENTS.md` first. New files are free; stay within `touches` for edits.
  `evidence/` real-data dirs are off-limits (D-0002); tests use fixtures only.
