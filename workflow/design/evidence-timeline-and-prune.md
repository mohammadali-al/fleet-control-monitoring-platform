# Design note: evidence self-describing manifest + safe prune + monitor "live history"

Status: **DESIGN IN PROGRESS** (not yet briefed as tasks). Captured 2026-11-30, **expanded after a second
external-AI consultation 2026-12-01** (storage-tier + resource telemetry). Tasks (real ids; old T-0097/98/99
labels in this note are stale — see §6): **T-0100 (agent-side session record — BRIEFED/ready)**, **T-0101
(worker resource logging — BRIEFED/ready)**, **T-0102 (pull carries session + command-in-export — BRIEFED,
after T-0100)**; the cold-tier + prune epics are **decomposed** into further name-keyed tasks (numbered at
creation) — see §6. (T-0096 = the upgrade-exclude-evidence-backup fix — unrelated.)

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
  it does **not** travel with a pull/export. (This is the gap T-0100 closes.)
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
  committed; don't switch). ⚠ **Correction (round 2):** VM **downsampling is Enterprise-only.** OSS path =
  a **short-retention** instance for raw 2s data (~30d) + a **long-retention** instance fed via **`vmagent`
  stream aggregation** (open source) producing 1-min aggregates. Store **counters** (`*_bytes_total`, CPU
  seconds), not computed rates.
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

## 5. Decisions — resolved by round-2 consultation (2026-12-01), + what's still the operator's call

**The universal rule (replaces the old "how many copies?" debate):** a copy may be deleted **only if ≥2
verified copies would remain in independent failure domains.** At capture there is inevitably 1 copy; keep
that window short. This governs every tier (worker, main, storage).

1. **Prune safety — RESOLVED.** Adopt the universal 2-copy rule. **VERIFIED = the *receiver* hashes bytes as
   it writes and matches the *signed manifest* hash** (not a sender-supplied hash; a re-read right after
   `fsync` mostly hits ZFS cache and proves little). At-rest integrity = **ZFS scrub (monthly)** + a **weekly
   random re-hash** of sampled objects (SHA-256 ~1 GB/s/core — re-hashing all 46G takes <1 min; stay SHA-256,
   it's the forensic standard).
2. **Middle tier (Zeek/Suricata) — UNCHANGED: skip now**, note as future. (Round 2 didn't push back; with
   pcap now *migrated to cold storage* rather than deleted, the pressure for a middle tier drops further.)
3. **Shrink-before-delete — SUPERSEDED.** The model is now *migrate raw pcap to cold storage*, not shrink/
   delete it. Age-based pruning **no longer applies to pcap**; destruction is **crypto-shred per engagement**
   (contract end / client request). So: no headers-only step; straight copy-to-cold, keep full pcap there.

**RESOLVED (A/B/C), 2026-12-01:** (C) drop custom agent, use **S3-on-ZFS**, storage box **dials main** +
reverse-tunnels its S3 port. (A/B) **One cold box; a 2nd is added only when the 1st nears full**
(capacity-driven, not redundancy). → **Cold tier holds 1 verified copy** — the §5 ≥2-rule is *relaxed* here;
accept that losing the box loses that pcap. On-box mitigation only: **ZFS raidz2 + Object Lock + scrub**. No
off-site/3-2-1 for now. Worker/main still delete their pcap once the single cold copy is **verified-on-receive**
(the short single-copy transit window is accepted, given both worker and main are storage-constrained).

**Earlier framing (superseded by the line above):**
- **(A) Confidentiality vs durability on the worker copy.** A worker sits in a client network (confidentiality
  risk → your earlier "eager delete"). But deleting after only *main* has verified leaves **1 copy**, which
  the rule forbids. Pick: **durability-first** (keep worker copy until a *storage box* verified → always ≥2)
  **or** **confidentiality-first** (delete after main verifies, *accept a short, written-down single-copy
  window*, and copy to storage **immediately** to keep it short). Lab context may favor durability-first.
- **(B) S3 server + off-site.** Which S3-compatible server (see §7) and whether a **3-2-1** off-site/offline
  copy is in scope (check client contracts first).
- **(C) Drop the custom "storage agent"?** Round 2 strongly says **reuse S3 on ZFS**, not a hand-rolled agent.
  Confirm we abandon the custom storage-agent protocol (supervisor concurs).

## 6. Planned tasks

⚠ **Task-ID correction (2026-12-01):** the old T-0097/T-0098/T-0099 labels in this note are **stale** — those
ids were consumed by unrelated work (upgrade-exclude-archive-fix, live-chart-and-parallel-probes,
monitor-defaults-edit-guard). Real allocation starts at **T-0100**. Mapping below. The **cold-tier** and
**prune** items are **epics**, to be split into doer-sized sub-tasks before running (see each row).

- **T-0100 evidence-session-manifest-and-command** — ✅ **briefed/ready** (`workflow/tasks/T-0100-…`).
  **Agent-side only** (after the split): extend `capture.SessionMeta` with command/user/host/target/start,
  populate it in `worker.go` for **all** sessions, and at session Close write a durable per-session record
  (command + ids + target + agent-clock times + counts + ordered segment hashes + session-root hash) in the
  machine evidence dir; tag each `SegmentEntry` with `session_id`; add a reconciliation helper. Durable (Tier 0),
  never pruned. Carrying it to the server + command-in-export is **T-0102**. (Signing deferred/future.)
- **T-0101 worker-resource-logging** — ✅ **briefed/ready** (`workflow/tasks/T-0101-…`). Independent, backend:
  §8 — persist CPU/Mem/Load/**Egress** (cumulative counters) to VM, **2s** interval. Panel egress *display* and
  per-command cgroup profiling were **split out** (below).

- **T-0102 evidence-pull-carries-session-and-command** — ✅ **briefed** (`after: T-0100`): T-0100 was split;
  this follow-up carries the per-session record through the **pull protocol** into the server archive and makes
  **JSON/CSV/PCAPNG export show the command** (pull today transfers only segment list+bytes,
  `internal/evidence/sync.go:230`, so this needs protocol+archive+export work — its own task).

**Forward plan (names, NOT fixed ids — ids are assigned by `wf new` at creation to avoid the earlier
T-0097/98/99 collisions; each is briefed when next to run; cold-tier/prune wait on the AIStor-Free setup +
T-0100/T-0101 landing):**

- **panel-resource-display** (front-end, after T-0101): show **EgressMbps** + CPU/RAM **history** in the panel.
  API already serializes `ResourceState` (`fleet.go:933`) → doer + reference repo, two-phase (front-end rule).
- **command-resource-profiling** (after T-0100): sample the **command's session cgroup** during exec
  (`SessionUsage`/`SessionRoot`), write **CPU-sec / memory.peak / avg / p95 / IO / PSI** rollup into the T-0100
  session record + a small compressed 2s series file beside it. Per-command stats stay **out of the TSDB** (§8).
- Cold tier → (a) storage-box installer + outbound **reverse-tunnel connector** + enroll + **panel-update**
  (`AgentUpdateState`); (b) main-server **S3 client** (AIStor Free) over the tunnel + **verify-on-receive**
  (receiver-hash vs signed manifest) + signed **receipts**; (c) **placement** (rendezvous, ≤~85%) + **Postgres
  catalog** (cache of boxes-as-truth) + reconciliation + rebuild drill. (One cold box / 1 copy per §5.)
- Prune/migration → (a) **migration state machine** (CAPTURED→UPLOADED→VERIFIED→COLD-VERIFIED→ELIGIBLE→evict)
  under the §5 rule, **per-agent** policy, **active-session exempt**, **re-hash before delete**, **tombstones**;
  (b) **idle auto-pull** (midnight, both idle) + **manual** button. *(Crypto-shred per engagement (§9) noted
  future inside the state machine; builds once the cold tier exists.)*
- Related/after: the "live history" timeline view (metrics + command briefs as interval annotations); VM
  `vmagent` rollup/retention topology (ops).

## 7. Storage-tier (cold evidence) — design after round-2 consultation (2026-12-01)

Field reality: main server `/var/lib/fleet-server` = **46G** (`archive/` ≈ all of it; `commands/` only
**1.6M**); host disk **135G, 90% full, 14G free**. ⚠ **46G of pcap is SMALL** (a 4TB disk holds ~90×). The
priority is **(0) fix the full disk this week** — start copying data off main / keep worker copies until main
has room — **without** letting the emergency force a rushed custom build. First real unknown to measure:
**growth rate** (GB/session × sessions/day).

**Model = 3-tier migration/tiering** (data moves down; each tier deletes only under the §5 universal rule):

```
worker agent (capture) --> main server (pull + verify) --> cold storage (S3-compatible on ZFS, final home)
```

⚠ **Both worker AND main are storage-constrained** (operator, 2026-12-01). So worker and main are **transit
only** — pcap is offloaded as fast as it is verified downstream; neither is meant to *hold* it. The ≥2 verified
copies (§5) live **in the cold tier** (2 boxes, or 1 box + offline), **never** on worker/main. End state:
worker = metadata only, main = metadata only (~1.6M), pcap = cold boxes. Bootstrap catch: main is already 90%
full, so a cold box must be stood up first to drain it.

⚠ **Connectivity: the storage box may be unable to accept inbound** (no outside SSH) and must **dial main
first** (operator, 2026-12-01). Plain S3 assumes the client (main) connects *to* the box, so reconcile by
having the box run its local S3+ZFS **plus a thin outbound connector that dials main and reverse-tunnels its
local S3 port** over the mTLS channel — the same `server_dial` direction Fleet agents already use. Main then
speaks S3 to a local tunnel endpoint. Manual install on the box is expected; enrollment = box dials home with
a token.

**Decision: reuse S3, don't build a storage agent.** Main server speaks **S3** (`aws-sdk-go-v2` or
`minio-go`) to an **S3-compatible server on ZFS** per box (reached over the storage-initiated reverse tunnel
above when the box can't accept inbound). Hand-rolling gets crash-consistency (fsync/rename/
partial-write) wrong and forfeits WORM, versioning, server-side `x-amz-checksum-sha256`, multipart-resume,
`rclone`/audit tooling. **ZFS underneath matters more than which server** (per-block checksums + scrub catch
silent corruption).
- **S3 server choice — DECIDED (operator, 2026-12-01): AIStor Free.** Plain MinIO Community Edition is
  **archived/read-only** (since ~Apr 2026), source-only, no binaries, last release Oct 2025, and **2026 CVEs
  are fixed only in the commercial AIStor line** — so frozen CE is unpatched (unacceptable for forensic
  evidence). MinIO points free users to **AIStor Free** (official free-licensed standalone successor, same S3
  API, still maintained) — our pick. ⚠ **Before T-0104 build: verify AIStor Free's license terms and that it
  supports Object Lock / WORM** (needed for write-once evidence). Rejected: frozen MinIO CE (unpatched), Ceph
  RGW (heavy), Garage (no Object Lock); SeaweedFS was the fallback if AIStor Free's license doesn't fit.

**If a custom node is ever built anyway, the minimum-safe shape:** enroll like a worker only with a
single-use/short-lived host-bound token + CSR generated on the box, **plus out-of-band admin approval of the
cert fingerprint** and a distinct identity (`spiffe://fleet/storage/<id>`) so a stolen worker cert can't pose
as storage; **mTLS both ways**; **no delete call in the API** (delete = local admin or signed+delayed order =
write-once by design); **content-addressed layout** (`objects/sha256/ab/cd/<hash>`, signed manifest beside
the data; temp→fsync→rename→fsync-dir); **verify-on-receive** = receiver hashes bytes vs the *signed
manifest* and returns a **signed receipt** (hash,size,box_id,path,time) the main server keeps.

**Placement (balanced, NOT greedy-fill):**
- Keep a session together on one box; **2 copies on 2 different boxes**. Choose boxes by **weighted free
  space / weighted rendezvous hashing** (predictable placement). **Never exceed ~80–85%** (ZFS perf cliff —
  so the old "<95%" target is wrong).
- **Add a box:** no active rebalance; new writes favor it by weight. Move data only above a high-water mark.
- **Lose a box:** the trigger that matters — mark **LOST** (human-confirmed; heartbeat timeout alone isn't
  enough), queue every session now <2 verified copies for rate-limited re-replication. Replacement box gets a
  **new `box_id`** (never reuse).

**Catalog & retrieval:** catalog lives in **forever-layer Postgres** (`object(hash,size,session_id)`,
`placement(hash,box_id,state,verified_at,receipt)`) but **the boxes are the truth, the catalog is a cache** —
boxes periodically report inventory (hash+size / Merkle root), a reconciliation job compares. Rebuildable by
reading the manifests beside each object; **pgBackRest WAL archiving** to a *different* box; **quarterly
rebuild drill** into a scratch DB. **Retrieve through the main server** (it checks permission, writes the
audit record who/session/why-ticket/when/hash, then streams or hands a short-lived presigned URL); never let
admins fetch direct (breaks chain of custody). Always ship the signed manifest with the data.

**Copy eagerly / evict lazily (one state machine):** start copying to storage **as soon as main verifies**;
a **watermark/age** decides *when* to evict and the **2-copy rule** decides *whether* eviction is allowed.
Eager worker-delete is then the same machine with a confidentiality policy, not a separate mechanism.
**Durability:** "retain forever" ≈ **3-2-1** (3 copies, 2 media, 1 off-site). Each guard covers a different
threat — ZFS raidz2 (disk) / 2nd box (box death) / Object-Lock-or-no-delete-API (operator error, compromised
acct) / scrub (silent corruption) / off-site (whole site). Check client contracts before any off-site/cloud.

## 8. Resource telemetry — design after round-2 consultation (2026-12-01)

Today: worker samples machine **CPU%, Mem%, LoadPerCPU, EgressMbps every 15s** (`internal/agent/resource.go`),
reported as `ResourceState` — **in-memory only, NOT persisted**, egress not surfaced, not per-command. The
watchdog sampler already supports **per-session cgroup** readings (`SessionUsage`/`SessionRoot`,
`internal/watchdog/metrics.go`) but the agent passes `nil` (machine-only).

Operator decisions (all confirmed sane by round 2):
1. **Show `EgressMbps` in the web panel.**
2. **Log** CPU/RAM/**Egress** — persist, not in-memory only.
3. **Sample every 2s** (was 15s). ✅ **~45 MB/day** @ 100 workers×10 series; interval doesn't change
   cardinality, only ingest rate (VM handles millions/s). **Do NOT use adaptive intervals** — a changing
   interval breaks `rate()` windows / staleness and makes gaps look like outages.

Round-2 design rules:
- **Store counters, not computed rates** (`*_bytes_total`, CPU seconds). Long-term via **`vmagent` stream
  aggregation** → 1-min instance (VM downsampling is Enterprise-only; see §3).
- **Per-command stats stay OUT of the TSDB** (a `session_id` label = unbounded series). Put a **rollup in the
  session record**: CPU seconds, **`memory.peak`** (true peak 2s sampling misses), avg + p95, I/O bytes,
  **PSI** (`cpu.pressure`/`memory.pressure`). Put the full 2s series as a **small compressed file beside the
  session manifest**.
- **cgroup v2 gotchas:** read cumulative counters (`cpu.stat usage_usec`) and diff; take the **last reading
  after processes exit, before removing the cgroup** (else lose the final interval); **work handed to a daemon
  escapes the cgroup** (`docker run`, `systemd-run`, calls to local services run in the daemon's cgroup → you
  miss its CPU/mem **and** its eBPF-captured traffic) — **detect and flag** this; cgroup v2 has **no network
  counters** — count egress bytes in the **eBPF program** we already have.
- **Egress = per-interface counters, physical NICs only** (exclude `lo`/`veth`/netns — else double-count).
  **Don't subtract** captured traffic from total; instead add a counter for the **agent's own pcap uploads**
  (also egress), so: machine total = session traffic (eBPF) + agent uploads + other.

Planned task **T-0101 worker-resource-logging** — persist CPU/Mem/Load/**Egress** counters to VM (short +
`vmagent`-aggregated long), surface egress in the panel, 2s interval; (pairs with T-0100) sample the
**command's session cgroup** during exec → rollup in the durable session record + compressed 2s series file.

## 9. Forever-layer hygiene — round-2 refinements (2026-12-01)

**Split fields by sensitivity.** Plain+indexed: timestamps, IDs, hashes, counts, resource stats. Sensitive:
command text, typed shell lines (expect passwords/tokens/`user:pass@`/JWTs), client-identifying targets. For
each sensitive field store **both** a **redacted** version (pattern-redact on ingest: password flags, Authz
headers, creds-in-URL, known key formats) for display/search **and** the **original, encrypted** (redaction
always misses something). **Crypto-shred unit = engagement, not session:** per-session key wrapped by a
**per-engagement** key; destroying the engagement key makes that engagement's pcap + encrypted command text
unreadable everywhere (storage, backups, WORM objects) — this is how "immutable" reconciles with "must be
destroyable." After shred the timeline keeps the skeleton (times, IDs, hashes, "content destroyed: engagement
closed"). **Keys off the storage boxes** in a key service on main (Vault transit or similar); back keys up to
a small, recorded set with a defined destruction procedure (an un-destroyable key backup defeats shredding).

## 10. Where to resume

**(0)** Relieve the main-server disk now (copy off / keep worker copies). **(1)** Operator calls §5 are
RESOLVED (one AIStor-Free cold box, 1 copy, storage dials main; §5/§7). **(2)** Tasks: **T-0100** (agent-side
record) + **T-0101** (resource logging) are **BRIEFED/ready** (independent, running via Codex); **T-0102**
(pull + command-in-export) is **BRIEFED**, `after: T-0100`. Then brief (names, numbered at creation):
panel-resource-display, command-resource-profiling, cold-tier (box+connector / S3 client / placement+catalog),
prune (state machine / idle auto-pull). See [[fleet-project-workflow]]; this note is the single source of truth.
