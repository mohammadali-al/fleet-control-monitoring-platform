# Design note: evidence self-describing manifest + safe prune + monitor "live history"

Status: **DESIGN IN PROGRESS** (not yet briefed as tasks). Captured 2026-11-30 so it survives a context
reset. Planned tasks: **T-0097 (session manifest + command)**, **T-0098 (safe evidence prune)**.
(T-0096 was used for the upgrade-exclude-evidence-backup fix — unrelated.)

## 1. The operator's ultimate goal

A long-term, browsable **"live history"**: for any moment in time, show (a) the monitor metrics
(availability/latency) and (b) a **brief of which commands were initiated/running at that moment**. Cheap to
keep ~forever and fast to browse.

**Constraint:** raw packet evidence is huge (tens of GB; 25G seen in the field, "retain forever"). Keeping all
of it long-term is impractical. Raw packets are still wanted occasionally for deep forensic consultation, but
the **commands + metadata must always be retained** (lightweight) even after raw evidence is pruned.

So: **separate a durable lightweight layer (metrics + command/session metadata) from a prunable heavy layer
(raw packet segments).**

## 2. What Fleet already has (maps to the plan)

- **cgroup v2 + eBPF per-session capture attribution** (§6) → solves "concurrent commands mix traffic".
- NTP-disciplined timestamps; per-packet `session_id` tagging (§6.1).
- Per-machine evidence **`manifest.json`** (segment-level: SHA-256, byte size, record count, time range,
  schema) + checksum-verified **pull**; archive at `<data-dir>/evidence/` (`evidence.OpenArchive`).
- **Backup server** = additive, checksum-verified SSH replica, never deletes (§7.5) → the "REPLICATED" copy.
- Monitor data in **VictoriaMetrics** + embedded **Grafana**; a **command overlay** already maps commands
  onto the monitor timeline (hover shows commands + packet counts per interval, §8.4).
- Command/session metadata (command text, kind, started, packets, dropped) lives in the **exec session store**
  (`internal/exec/session.go`), joined to segments by `session_id` — **NOT** inside the evidence archive, and
  it does **not** travel with a pull/export. (This is the gap T-0097 closes.)
- Capture drop accounting per segment (§6.3b); reserved zstd flag (off); payload trim to ≤4KB.

## 3. External AI consultation — key takeaways (genericized; it validated the split)

This is the standard **index-vs-blob** pattern (Arkime/Moloch, Stenographer). Recommendations:

- **Three tiers (add a middle):**
  - Tier 0 (keep forever): metrics + command/session records (few KB/session).
  - Tier 1 (months–years): **flow/protocol metadata** extracted from pcap via **Zeek / Suricata** (conn/http/
    dns/tls logs) — ~1–5% of pcap size, answers most "what happened" without packets.
  - Tier 2 (days–weeks, or until pinned): raw pcap.
  - Shrink before delete (headers-only `editcap -s 128`, or first N KB per flow) + **zstd**.
- **Per-session signed manifest = source of truth**, DB = rebuildable index. Manifest holds: ids, command,
  target, start/end (agent + server clock) + **measured clock offset**, capture filter/snaplen/tool versions,
  packet+drop counts, **ordered segment hashes + a session root hash**, **agent-signed** (chain of custody).
  Also write `session_id` into each segment's pcapng Section Header Block comment. On prune, write a
  **tombstone** (`pruned_at`, reason, policy version, last verified hashes) so the timeline shows
  "evidence pruned on X, hash Y" instead of a dead link. Nightly **reconciliation** job: DB ↔ manifests ↔ store.
- **Retention by value signals, not just age:** auto-**pin** (never auto-prune) if linked to a finding/ticket,
  operator-flagged, command failed/abnormal, or overlaps a metrics anomaly. Unpinned: raw 14–30d → headers-only
  90d → delete; Tier 1 stays. Disk watermarks = backstop only.
- **Safe prune = explicit state machine per segment** (unknown state ⇒ never delete):
  `CAPTURED → UPLOADED → VERIFIED → REPLICATED(N) → ELIGIBLE → PENDING_DELETE → DELETED (tombstone)`.
  - **VERIFIED = server re-reads the stored object and hash matches** (HTTP 200 on upload is NOT enough).
  - **REPLICATED = N≥2 verified copies** in independent failure domains.
  - Agent deletes its **last** copy only after the server reports REPLICATED.
  - Two-phase delete (PENDING_DELETE → grace ~7d → re-check holds → delete). Separate pruner job with its own
    creds, rate limit, dry-run, and a "never delete > X%/run" cap. Periodic **scrubbing** (re-hash at rest).
  - **Crypto-shredding** (per-session key; prune = destroy key) is the strongest — else a backup restore can
    silently resurrect deleted data.
- **Correlation:** server mints `command_id`/`session_id` (UUIDv7/ULID, time-sortable) **at dispatch**; record
  exists before capture → agent crash leaves "orphaned/incomplete", not nothing. chrony + measured offset;
  separate agent-time vs server-receive-time fields (UTC). Monotonic **seq per agent**, idempotent ingest on
  `(agent_id, seq)`. Store each command as a **time interval** (Postgres `tstzrange` + GiST; "what ran at t"
  = `during @> t`).
- **Rollups:** metrics raw (10s) 14–30d → 1min 90d → 1hr forever; store **mergeable aggregates** (up/total
  counts, **histograms/sketches** — NOT stored p95). Commands: keep every record (few); precompute per-bucket
  counts. They recommended **TimescaleDB + Grafana annotations** — but **we stay on VictoriaMetrics** (already
  committed; VM downsampling/retention covers the rollup need; don't switch).
- **Pitfalls:** missing data ≠ downtime (probe heartbeats + explicit "no data" state + multi-vantage);
  concurrent-command attribution (Fleet already does cgroup/eBPF — good); **secrets in the forever layer**
  (command text can hold creds/client data — redact/encrypt + honor contract "destroy after N days"); never put
  `session_id`/`command_id` in TSDB labels (cardinality); record kernel **and** interface drop counts; resumable
  rate-limited pulls (Fleet pull already resumes); **rotate segments on session boundaries** so a segment never
  spans two sessions (else can't prune cleanly).
- Reuse rather than build: Arkime (closest; read its docs), Zeek/Suricata (tier 1), MinIO/S3 + Object Lock +
  lifecycle (tiering), chrony. Build only: dispatch-time ID minting, manifest format + signing, the pruning
  state machine, and the reconciliation job.

## 4. Operator's locked corner-case decisions (2026-11-30)

1. **Eager** delete on confirm (not lazy/under-pressure).
2. Pull cadence: **auto at midnight when both agent and main are idle**, plus a **manual** button.
3. Policy scope: **per agent**.
4. **Active/in-progress session's segments are exempt** from prune (only sealed segments).
5. **Re-hash the local segment and match the server's confirmed SHA-256 before delete** — yes.
6. Interactive **shell** sessions: **capture the typed command-lines too** (not just a label). ⚠ This puts
   operator keystrokes/commands into the forever layer — accept the privacy/secret surface (lab context).

## 5. OPEN decisions — needed before briefing T-0098 (the expert pushes back on #1)

1. **Prune safety.** Operator earlier chose "delete after **main-server** confirms (1 copy)." Expert strongly
   advises: (a) **VERIFIED = re-read the stored copy** (not just received), and (b) **N≥2 verified copies**
   (main **+ backup**) before the agent drops its last copy. → Decide: **main-only** vs **main+backup**.
   (Supervisor rec: at minimum adopt VERIFIED-by-reread; use main+backup when a backup server is configured.)
2. **Middle tier (Zeek/Suricata flow metadata).** Build now, or **skip for now** (just durable Tier-0 +
   prunable raw)? (Supervisor rec: skip now, note as future.)
3. **Shrink-before-delete** (headers-only / first-N-KB + zstd intermediate step), or **straight delete** when
   eligible? (Supervisor rec: straight delete now; revisit.)

## 6. Planned tasks

- **T-0097 evidence-session-manifest-and-command:** add a **per-session metadata/manifest** to the archive
  (command + ids + target + times + clock offset + counts + ordered segment hashes + session root hash; write
  `session_id` into the pcapng SHB). Make the archive **self-describing** so pull/export carry the command
  (also fixes the long-standing "JSON export has no command"). Possibly agent-signed. Durable (Tier 0), never
  pruned. This is independently shippable and unblocks the timeline + prune.
- **T-0098 evidence-safe-prune:** the prune **state machine** (VERIFIED-by-reread → REPLICATED(decision #1) →
  eligible → tombstone), **per-agent** policy (keep | delete-after-verified-pull), **eager** delete of sealed
  confirmed segments, **active-session exempt**, **re-hash before delete**, **nightly idle auto-pull** + manual
  button, **tombstones** in the record/timeline. Backup stays additive/copy-only. Gated on the 3 open decisions.
- Related/after: the "live history" timeline view (extend the existing monitor-history + command overlay into a
  durable long-range browse: metrics + command briefs as interval annotations); VM rollup/retention tuning.

## 7. Where to resume

Answer the 3 open decisions in §5, then brief T-0097 (can start independently) and T-0098. See
[[fleet-project-workflow]] conventions; this note is the single source of truth for the evidence
timeline/prune design.
