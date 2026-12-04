---
id: T-0104
title: opaque-evidence-sync-backup
state: running
touches: [internal/evidence/sync.go, internal/evidence/manifest.go, internal/evidence/archive.go, internal/capture/manifest.go, internal/capture/session_manifest.go, internal/channel/envelope.go, internal/channel/agent.go, internal/channel/agentdial.go, internal/channel/server.go, internal/agent/evidence.go, internal/agent/worker.go, internal/fleet/fleet.go, internal/fleet/observe.go, internal/backup/backup.go, internal/backup/restore.go, internal/backup/diff.go]
tests: [agent, server]
after: [T-0103, T-0102]
shares: {}
model: {claude: "opus high"}
operator_check: "Synthetic binary evidence keeps identical bytes/hashes from worker to main to backup and restored main; interrupted transfers resume, command/session metadata arrives, and incompatible old receivers are reported without data loss or transcoding."
---

## Why
The server currently reads packet JSON to attribute an arriving segment and backup digest reuse
assumes a JSON manifest. Prepare an opaque binary receiver and version negotiation before new
agents write binary evidence. This includes T-0102's landed session/command synchronization; do
not implement a second competing schema. See `workflow/design/binary-evidence-storage.md`.

## What to build
### Backend sync, archive and backup; no frontend

Before implementation, write this task's `contract.md` covering binary frame
layout/limits, per-connection capability state, object/session identity, durable
publication/ack ordering and bounded control/evidence interleaving. Obtain
supervisor approval. Reuse the reviewed predecessor codec and T-0102 APIs.

1. After T-0102 is reviewed, re-audit its session exchange/reconciliation APIs and use them. Negotiate
   independent storage/container/schema/compression and binary-transfer capabilities before any
   new object is sent. No version-number guesses or advertising binary as legacy NDJSON.
2. Reuse mTLS WebSocket identity/admission and envelope correlation. Add bounded binary chunk
   frames for capable peers, with typed object ID/digest/offset/length/EOF/error fields and safe
   concurrency with control messages. JSON control messages may remain; large object chunks must
   not be base64 on the negotiated binary path. Preserve legacy transfers for legacy objects.
3. Transfer compressed segment bytes unchanged plus hash-bound binary summary/session metadata.
   Resume partial files by physical digest and stored-byte offset. Verify all required sizes and
   SHA-256s before atomic publication/ack; reject mismatches, unsolicited ranges, changed objects,
   path traversal, cross-machine/session attribution and contradictory metadata. No decompression
   or packet parsing at receive, attribution, normal reconciliation or acknowledgment.
   Session records need independent version/digest offers, acknowledgments and retries: a zero-
   packet session and final metadata completed after its last segment acknowledgment must reach
   main even when the pending segment list is empty. Test lost metadata acknowledgments/reconnect.
4. Archive paths and indexes follow the shared design: binary manifests/session files, deterministic
   mixed/unattributed legacy placement, full logical identity/provenance. Concurrent updates and
   crashes cannot expose metadata claiming absent files or lose another session. Update `Need`,
   native logical dedup and resume; preserve raw conversion provenance and source documents.
   T-0107 owns legacy-versus-converted arbitration once its actual one-to-many receipt format
   exists, with the final mixed-replica integration gate in T-0108.
5. Support mixed legacy/binary inventories. Legacy bytes are held as legacy; missing membership or
   counts are explicitly unknown until offline conversion. Do not silently run `scanSessions` on
   legacy/new packet bodies. Incompatible peers retain unsent objects and get a clear actionable
   status; no deletion, lossy fallback or implicit export/transcode.
6. Back up/restore binary objects and metadata byte-for-byte; index discovery reads the binary
   evidence manifest and recognizes both layouts. The SSH backup stays storage-only and does not
   need CBOR/zstd programs. Preserve additive `data/`, `history/` and checksum-before-commit behavior;
   ordinary backup `meta/index.json` may remain JSON. Never rewrite historical backup digests.
7. Keep new capture writes feature-gated. Integration tests inject a packet decoder that fails if
   called: binary ingest, re-pull, restart, backup and restore must still pass. Cover interrupted
   binary/control interleaving, checksum failure/retry, metadata/object ordering, concurrent
   sessions, wrong identity, old/new peer matrices, disk pause and restored opaque-byte equality.
   Include metadata-only sessions and post-segment session-finalization delivery.

## Out of scope
No new capture default, packet decoding for browsing/reporting, frontend, actual backup logins,
offline converter, pruning/cold storage, retention changes or production operations. Old peers
are not made to understand an unsupported format by transforming packet data behind the scenes.

## Done means
- Receiver/archive/backup/restore handle new evidence without opening packet records; binary
  bytes/hashes remain identical and complete session/command metadata is retained.
- Mixed-version behavior is deterministic, resumable and explicit; no duplicate logical captures,
  unsafe publication, silent downgrade or loss. All legacy-specific tests reflect known metadata.
   Native replay/conflicts are checked here; converted-replica deduplication is an explicit
   T-0107 deliverable and must pass before final batch approval or activation.
- Agent/server groups, relevant race tests, vet and reproducible build pass; report actual
  negotiated wire bytes in an isolated synthetic sync test. Runtime writing remains gated.

## Facts this brief relies on
- Archive commit currently scans packet records: `internal/evidence/archive.go:215`,
  `internal/evidence/archive.go:257`.
- JSON manifest/chunk payloads: `internal/evidence/manifest.go:30`,
  `internal/evidence/manifest.go:44`; channel writes text envelopes: `internal/channel/envelope.go:424`.
- Resume/hash/commit sequence: `internal/evidence/sync.go:458`.
- Current idle push suppresses offers without pending segments: `internal/evidence/sync.go:197`.
- Agent idle-offer path: `internal/agent/evidence.go:31`, `internal/agent/evidence.go:128`.
- Backup paths and additive policy: `internal/backup/backup.go:17`,
  `internal/backup/backup.go:81`; manifest digest discovery: `internal/backup/backup.go:526`.
- Restore entry point: `internal/backup/restore.go:43`.
- T-0102 is a draft prerequisite: `workflow/tasks/T-0102-evidence-pull-carries-session-and-command/task.md:1`.

## Notes for the doer
Read AGENTS.md, enforced rules, shared binary design, D-0002/D-0006 and predecessor format spec.
While merge approval is withheld, run only on a stack containing both reviewed dependencies;
see `workflow/design/binary-evidence-execution.md`. Serial task order resolves overlapping files; do not
start T-0105 concurrently. Use fake agents/SSH remotes and generated certs only. Stop on hook
refusal; append log + wf footer and commit within touches. Supervisor runs the whole suite on
the task branch; trial merges remain deferred until explicitly authorized.
