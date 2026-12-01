---
id: T-0100
title: evidence-session-manifest-and-command
state: ready            # draft | ready | running | blocked | review | changes | merged | closed
touches: [internal/capture/manifest.go, internal/capture/records.go, internal/evidence/export.go, internal/evidence/archive.go]
tests: [agent, server]
after: []
shares: {}
model: {claude: "sonnet high"}
operator_check: "A pulled/exported evidence archive is self-describing: it carries, per capture session, the command that produced it (plus ids, target, start/end times, packet/drop counts, the ordered segment SHA-256s and a session-root hash). A JSON or PCAPNG export of a session now shows the command (previously absent); a PCAPNG export carries the session_id in its Section Header Block. No raw packets are needed to answer 'what command produced this and when'."
---

## Why

Today the evidence archive is **not self-describing**: the per-machine `manifest.json` is a segment-level index
(`internal/capture/manifest.go:24` `SegmentEntry` — file, SHA-256, bytes, records, dropped, time range, schema;
**no `session_id`, no command**), and the command/session metadata lives separately in the exec session store
and the server's `commands/history.jsonl` (`internal/fleet/fleet.go:364`). That metadata **does not travel with
a pull or export** — so a pulled archive, or a JSON/PCAPNG export, cannot say *which command* produced the
packets (the long-standing "JSON export has no command" gap). This is the **Tier-0 durable layer** of the
evidence-timeline/prune design (`workflow/design/evidence-timeline-and-prune.md`): the lightweight
command+metadata record that must survive **forever**, including after the raw packets are pruned/migrated to
cold storage. It is the foundation the prune (T-0102) and cold-tier (T-0101) work builds on, and it is
independently shippable.

## What to build

**Backend (agent capture + evidence archive/export). No frontend.**

1. **Tag segments by session.** Add `SessionID string json:"session_id"` to `SegmentEntry`
   (`internal/capture/manifest.go:24`) and populate it when a segment is finalized (the capture context already
   carries the session id — `internal/capture/capture.go:266`, and every record has `SessionID`
   `internal/capture/records.go:66`). A segment belongs to exactly one session (segments already rotate on
   session boundaries); if an existing manifest has segments without the field, treat empty as "unknown" and do
   not fail to load. Bump the manifest `SchemaVersion` and keep `LoadManifest` backward-compatible with old
   manifests that lack the field.

2. **Add a per-session manifest record** to the archive (a new type, e.g. `SessionManifest`, persisted in the
   machine evidence dir — a `sessions.json` alongside `manifest.json`, or a `session_id`-keyed section; the doer
   picks the cleaner shape, but it MUST be loadable/rebuildable and additive). Each session record holds:
   - ids: `session_id`, and the correlation ids already on the session (`command_id`/maneuver/run/item) —
     source `internal/exec/session.go:45` `SessionInfo` (ID, Command, User, Host, Mode, ManeuverID, RunID,
     ItemID, Replica, Start, End, ExitCode, Finished, CgroupPath);
   - `command` (the full command text), `user`, `host`, `mode`, `target` (the command's target if available);
   - times: session **start/end in the agent clock**; leave an **explicit field for the server-receive time and
     a measured clock offset** (`server_time`, `clock_offset_ns`) — populate the offset if a measured value is
     already available at pull time, else write it as unset (0 / null) and document it; do NOT invent an offset;
   - counts: total packets and total dropped for the session (sum of its segments);
   - **ordered list of that session's segment SHA-256s** (in capture order) and a **session-root hash** =
     SHA-256 over the concatenated ordered segment hashes (so the whole session has one tamper-evident digest).

3. **Make export carry the command.**
   - `ExportJSON` (`internal/evidence/export.go:171`) and `ExportCSV` (`:146`): include the **command** (and
     `session_id`, already available) for each session/record in the output. Keep the existing columns; add
     command without breaking the current schema (document the addition).
   - `ExportPCAPNG` (`internal/evidence/export.go:218`): write the **`session_id`** (and command, if it fits)
     into the pcapng **Section Header Block comment** so the exported capture is self-identifying in Wireshark.

4. **Keep it rebuildable & verifiable.** The session manifest must be derivable/validatable from the segments
   present (a reconciliation helper that, given the segments, recomputes the ordered hashes and session-root
   hash and compares). This is what the prune/reconciliation job will call later.

## Out of scope

- **Agent signing** of the session manifest (chain-of-custody signature). Design calls it "possibly signed";
  leave a clearly-named placeholder/field for a future signature but do NOT implement signing here.
- Pruning, deletion, migration, cold storage, or any S3/ZFS work (T-0102 cold tier / T-0103 prune).
- Per-command CPU/RAM/egress resource stats in the session record (that is T-0101; this brief is capture
  metadata only — do not add resource sampling).
- Changing the pull/sync wire protocol beyond carrying the new archive files that already travel with a pull
  (if the new `sessions.json` lives in the machine evidence dir, confirm the existing pull copies it; do not
  redesign sync).
- VictoriaMetrics, panel, Grafana.

## Done means

- `SegmentEntry` has `session_id`; `manifest.json` loads old (field-less) and new manifests; `SchemaVersion`
  bumped.
- A completed capture session produces a session manifest record with command + ids + target + agent-clock
  start/end + (server_time/clock_offset fields present) + packet/drop counts + ordered segment hashes + a
  session-root hash, and the record round-trips (write → load → equal).
- `ExportJSON`/`ExportCSV` include the command; `ExportPCAPNG` writes `session_id` into the SHB comment.
- A reconciliation helper recomputes and validates the session-root hash from the segments on disk.
- `scripts/test.sh agent` and `scripts/test.sh server` pass; new unit tests cover: schema back-compat load,
  session-manifest round-trip, session-root hash recompute, and command-present-in-export. `scripts/build.sh`
  reproducible. Do NOT run against real data dirs (`evidence/` is off-limits, D-0002) — use fixtures.

## Facts this brief relies on

- Segment index, no session/command: `internal/capture/manifest.go:24` (`SegmentEntry`), `:38` (`Manifest`:
  SchemaVersion/Machine/Segments), `LoadManifest` `:49`. `ManifestName = "manifest.json"` `:16`.
- Records carry `SessionID`: `internal/capture/records.go:66`; capture context carries it:
  `internal/capture/capture.go:266`, set on records at `:248`.
- Session metadata source: `internal/exec/session.go:24` (`Session`), `:45` (`SessionInfo`), `:67` (`Info()`),
  `:59` (`CgroupPath`).
- Exports lacking command: `internal/evidence/export.go:146` (`ExportCSV`, header `:139`), `:171`
  (`ExportJSON`, `flatRecord` `:133`), `:218` (`ExportPCAPNG`). `Selector` has session/time filters `:25`,
  `hasSession` `:53`.
- Server command log (separate, durable): `internal/fleet/fleet.go:364` `commands/history.jsonl`.
- Archive open/root: `internal/evidence/archive.go` — `ArchiveDir = "archive"` (`:20`), root built as
  `filepath.Join(dataDir, ArchiveDir)` (`:95`), i.e. the **server** archive is `<data-dir>/archive/`
  (opened via `evidence.OpenArchive` at `internal/fleet/observe.go:67`). NOTE: the **agent** capture side uses
  a separate `<data-dir>/evidence/` dir (`capture.EvidenceDirName = "evidence"`, `internal/capture/capture.go:17`)
  — that is where the per-machine `manifest.json` (and your new session manifest) live on the agent; the
  server stores pulled segments under `<data-dir>/archive/<machine>`. Keep the two straight.
- Design source of truth: `workflow/design/evidence-timeline-and-prune.md` §2, §6 (T-0100 row).

## Notes for the doer

- This is **Tier-0 durable metadata** — correctness and back-compat matter more than cleverness. Never break
  loading of an existing `manifest.json`.
- A segment belongs to **one** session (segments rotate on session boundaries). If you find a segment spanning
  two sessions, stop and flag it in `log.md` — that's a capture-rotation bug, not something to paper over.
- Keep the agent-clock vs server-clock distinction explicit in field names; do not collapse them. The measured
  offset is populated by later correlation work — your job is to make the fields exist and be honest when unset.
- Read `workflow/rules/enforced.md` and `AGENTS.md` first. New files are free; stay within `touches` for edits.
- `evidence/` real-data dirs are off-limits (D-0002, `workflow/project.yml:20`); tests use fixtures only.
