---
id: T-0100
title: evidence-session-manifest-and-command
state: merged            # draft | ready | running | blocked | review | changes | merged | closed
touches: [internal/capture/capture.go, internal/capture/manifest.go, internal/capture/segments.go, internal/capture/records.go, internal/agent/worker.go]
tests: [agent]
after: []
shares: {}
model: {claude: "sonnet high"}
operator_check: "On each worker, a completed capture session now writes a durable per-session record beside its evidence: the command that produced it, user/host/mode, ids, agent-clock start/end, packet/drop counts, the ordered segment SHA-256s and a session-root hash — and every segment is tagged with its session_id. This is the forever record that survives after raw packets are pruned. (Carrying it to the server and showing the command in exports is the follow-up task T-0102.)"
---

## Why

Today the evidence archive is **not self-describing**: the per-machine `manifest.json` is a segment-level index
(`internal/capture/manifest.go:24` `SegmentEntry` — file, SHA-256, bytes, records, dropped, time range, schema;
**no `session_id`, no command**), and the command/session metadata lives separately in the exec session store
and the server's `commands/history.jsonl` (`internal/fleet/fleet.go:364`). That metadata **does not travel with
a pull or export**. This task builds the **agent-side** half: on each worker, write a durable per-session
record (the command + metadata) beside the evidence and tag each segment with its `session_id`. This is the
**Tier-0 durable layer** of the evidence-timeline/prune design
(`workflow/design/evidence-timeline-and-prune.md` §2, §6): the lightweight command+metadata record that must
survive **forever**, including after the raw packets are pruned/migrated to cold storage.

**Scope boundary (the split):** carrying this record to the **server** through the pull protocol, and making
JSON/CSV/PCAPNG **exports show the command**, is a separate follow-up — **T-0102
evidence-pull-carries-session-and-command** — because the pull wire protocol today transfers only the segment
list + segment bytes (`internal/evidence/sync.go:230` "only segments listed in the manifest are served"), so a
new session record does not reach the server without protocol changes. This task does NOT touch sync/export.
(`session_id` on `SegmentEntry`, added here, *does* already ride the existing pull — that is fine and wanted.)

## What to build

**Backend, agent capture only. No evidence/export, no sync, no frontend.**

1. **Tag segments by session.** Add `SessionID string json:"session_id"` to `SegmentEntry`
   (`internal/capture/manifest.go:24`). The entry is built in `SegmentWriter.finalizeLocked`
   (`internal/capture/segments.go:347`, the `w.manifest.Add(SegmentEntry{...})` at `:367`), but the
   `SegmentWriter` does **not** currently know its session id — so:
   - Add an unexported `sessionID string` field to `SegmentWriter` (`internal/capture/segments.go:157`).
   - Set it in `CaptureWithMeta` right after `sw, err := NewSegmentWriter(...)` (`internal/capture/capture.go:210`,
     where the `sessionID` param is in scope) — e.g. `sw.sessionID = sessionID` (same package; **do not**
     change `NewSegmentWriter`'s signature — that would break its call sites/tests).
   - In `finalizeLocked`, set `SessionID: w.sessionID` on the `SegmentEntry`.
   ⚠ Note: `Manifest().Entries()` is **machine-wide** — every session's `SegmentWriter` shares the one
   `manifest.json` (`internal/capture/manifest.go:69-71`), so entries from other sessions are present too. That
   is why the session_id tag matters (downstream filters on it). A segment belongs to exactly one session.
   Back-compat: an existing manifest's segments lack the field — treat empty as "unknown", do not fail to load.
   Bump the manifest `SchemaVersion`; keep `LoadManifest` backward-compatible.

2. **Carry the command metadata into capture.** The command/user/host/times exist on the exec session
   (`internal/exec/session.go:45` `SessionInfo`) and the worker already has that session `s` in hand when it
   starts capture (`internal/agent/worker.go:318`), but today it passes a `capture.SessionMeta`
   (`internal/capture/capture.go:73`) that only carries Mode/ManeuverID/RunID/ItemID/Replica, and **only for
   maneuver/replica sessions** (the `else` branch uses `c.Capture(s.ID, cg)` with empty meta). To stamp the
   command into the archive for **every** session:
   - **Extend `capture.SessionMeta`** with `Command`, `User`, `Host`, and the session **StartTime**
     (agent clock). (Keep the existing fields: Mode/ManeuverID/RunID/ItemID/Replica.) There is **no** separate
     "target" field on the session — the target is implicit in the command text; do not add one.
   - **In `worker.go` `sessionStart(s *exec.Session)` (`:298`, capture-start at `:313-326`)** build the meta
     from the **exported** session fields — `s.Command`, `s.User`, `s.Host`, `s.Mode`, `s.ManeuverID`, `s.RunID`,
     `s.ItemID`, `s.Replica` — and set `StartTime` to `s.Info().Start` if non-zero, else `time.Now()`
     (`s.Info()` returns `SessionInfo`, `internal/exec/session.go:67`). Pass this meta for **all** captured
     sessions, not just maneuver/replica: when the capturer is a `metaCapturer`, always go through
     `CaptureWithMeta` (drop the `s.ManeuverID != "" || s.Mode == exec.ModeReplica` restriction); fall back to
     `c.Capture(s.ID, cg)` only when the capturer is not a `metaCapturer`. `liveCapturer.CaptureWithMeta`
     already forwards meta (`internal/agent/config_apply.go:191`) — no new interface needed.

3. **Write a per-session manifest record** at session **Stop**, when the segment list is final.
   `SessionCapture.Stop` (`internal/capture/capture.go:343`) finalizes — it calls `sc.sw.Close()` then reads
   `sc.sw.Manifest().Entries()` (`:356`). Because `Entries()` is **machine-wide**, select **this session's**
   segments by filtering `e.SessionID == sc.SessionID` (the tag from step 1), in their existing (capture) order.
   The `SessionMeta` is already on the capture as `sc.Meta` (`SessionCapture.Meta`, `capture.go:267`). Write the
   record after `sc.sw.Close()` so all segments are finalized. Persist a `SessionManifest`
   in the **machine evidence dir** (a `sessions.json` alongside `manifest.json`, or a `session_id`-keyed file;
   doer picks the shape, but it MUST be additive, loadable and rebuildable). Each record holds:
   - ids: `session_id` + maneuver/run/item/replica (from `SessionMeta`);
   - `command`, `user`, `host`, `mode` (from the extended `SessionMeta`);
   - times: **start (agent clock)** from `SessionMeta.StartTime`, **end** = Stop time; leave explicit **unset**
     fields `server_time`/`clock_offset_ns` for later correlation (do NOT invent an offset);
   - counts: total records and total dropped for the session (sum of its `Entries()`);
   - **ordered list of this session's segment SHA-256s** (capture order) + a **session-root hash** = SHA-256
     over the concatenated ordered segment hashes (one tamper-evident digest per session).
   Interactive **shell** sessions capture the typed command-lines too (D-ref §4.6 of the design) — if the
   session's command text is empty for a non-command session (one-shot/PTY), write the record with an empty
   command rather than skipping it.

4. **Keep it rebuildable & verifiable.** The session manifest must be derivable/validatable from the segments
   present (a reconciliation helper that, given the segments, recomputes the ordered hashes and session-root
   hash and compares). This is what the prune/reconciliation job will call later.

## Out of scope

- **Agent signing** of the session manifest (chain-of-custody signature). Design calls it "possibly signed";
  leave a clearly-named placeholder/field for a future signature but do NOT implement signing here.
- Pruning, deletion, migration, cold storage, or any S3/ZFS work (T-0102 cold tier / T-0103 prune).
- Per-command CPU/RAM/egress resource stats in the session record (that is T-0101; this brief is capture
  metadata only — do not add resource sampling).
- **The pull/sync wire protocol, the server archive, and evidence EXPORT (command in JSON/CSV, session_id in
  the pcapng SHB)** — all of that is the follow-up **T-0102**. Do NOT touch `internal/evidence/*` or
  `internal/channel/*` here.
- VictoriaMetrics, panel, Grafana.

## Done means

- `SegmentEntry` has `session_id`; `manifest.json` loads old (field-less) and new manifests; `SchemaVersion`
  bumped.
- A completed capture session produces a session manifest record with command + ids + agent-clock
  start/end + (server_time/clock_offset fields present but unset) + packet/drop counts + ordered segment hashes
  + a session-root hash, and the record round-trips (write → load → equal). All captured sessions get a record
  (not just maneuver/replica).
- A reconciliation helper recomputes and validates the session-root hash from the segments on disk.
- `scripts/test.sh agent` passes; new unit tests cover: schema back-compat load, session-manifest round-trip,
  session-root hash recompute, and that `worker.go` now passes command metadata for a normal (non-maneuver)
  session. `scripts/build.sh` reproducible. Do NOT run against real data dirs (`evidence/` is off-limits,
  D-0002) — use fixtures.

## Facts this brief relies on

- Segment index, no session/command: `internal/capture/manifest.go:24` (`SegmentEntry`), `:38` (`Manifest`:
  SchemaVersion/Machine/Segments), `LoadManifest` `:49`. `ManifestName = "manifest.json"` `:16`.
- Records carry `SessionID`: `internal/capture/records.go:66`, set via `buildFromDecoded(sc.SessionID, …)`
  `internal/capture/capture.go:315`. `SessionCapture.SessionID`/`Meta` fields `:266-267`, initialized in
  `startSessionWithMeta` (`SessionID: sessionID` at `:248`). `CaptureWithMeta` creates the `SegmentWriter`
  (`:210`) with the `sessionID` in scope.
- Segment entry build: `SegmentWriter.finalizeLocked` `internal/capture/segments.go:347` → `w.manifest.Add(
  SegmentEntry{…})` `:367`; `SegmentWriter` struct `:157`, `NewSegmentWriter` `:177` (takes no sessionID today).
- Session metadata source: `internal/exec/session.go:24` (`Session`), `:45` (`SessionInfo`), `:67` (`Info()`),
  `:59` (`CgroupPath`).
- Capture metadata plumbing: `capture.SessionMeta` `internal/capture/capture.go:73` (only Mode/Maneuver/Run/
  Item/Replica today); `CaptureWithMeta` `:209`, `Capture` (empty meta) `:204`. Worker starts capture at
  `internal/agent/worker.go:316-326` — passes meta **only** for maneuver/replica (`s.ManeuverID != "" ||
  s.Mode == exec.ModeReplica`), else `c.Capture(s.ID, cg)`; `s` (the `exec` session) has Command/User/Host/
  Mode/ids. Passthrough: `liveCapturer.CaptureWithMeta` `internal/agent/config_apply.go:191`.
- Session finalize/manifest: `SessionCapture.Stop` `internal/capture/capture.go:343` finalizes (`sc.sw.Close()`
  then builds `Summary`), per-session `Summary` reads `sc.sw.Manifest().Entries()` `:356`. `SessionCapture`
  carries `SessionID` and `Meta SessionMeta` (`capture.go:266` region). Each session has its OWN `SegmentWriter`/
  `Manifest` over the shared `manifest.json` (`internal/capture/manifest.go:69-71`); append via `Manifest.Add`
  `:89`, read via `Entries()` `:130`.
- Agent evidence dir (where your new session record lives, beside `manifest.json`): `<data-dir>/evidence/`
  (`capture.EvidenceDirName = "evidence"`, `internal/capture/capture.go:17`). (The SERVER's pulled archive is a
  separate `<data-dir>/archive/` dir — not touched here; it is the follow-up T-0102's concern.)
- Pull protocol carries only the segment list + bytes (so a new session file won't reach the server here):
  `internal/evidence/sync.go:230`. That is why export/server work is split into T-0102.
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
