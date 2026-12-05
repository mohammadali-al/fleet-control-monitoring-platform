---
id: T-0107
title: offline-evidence-converter
state: ready
touches: [internal/evidence/archive.go, internal/evidence/binary_archive.go, internal/evidencestore/store.go, internal/evidenceformat/schema.go]
tests: [server, agent, scripts/test-evidence-converter.sh]
after: [T-0106]
shares: {}
model: {claude: "opus high"}
operator_check: "Run inventory/dry-run on copied evidence and backup directories, then convert to a separate destination and verify it; loose seg-/session- files, old history versions and partial sources are reported correctly. Originals and backup indexes remain unchanged and no JSON evidence is created in the final tree."
---

## Why
The operator has existing `seg-*` and `session-*` files in active trees and other backup locations.
Deliver an additional standalone script/tool to convert these to the same final binary layout,
without starting Fleet or risking the only copy. The converter is the explicit migration-time
exception to export-only packet decoding. Full contract: shared binary design's converter section.

## What to build
### Standalone backend utility and wrapper; no frontend

1. Add `cmd/fleet-evidence-convert/` and `scripts/convert-evidence.sh`, backed by T-0103's shared
   codec/legacy adapters (no shell/Python duplicate parser). Add a new conversion package if needed.
   Existing archive/store/schema files are in touches solely for verified converted-replica
   mapping validation/publication and deduplication below;
   request an explicit scope amendment if another existing shared API is missing.
   Package integration is T-0108, but the wrapper must accept an explicit converter binary path.
2. Provide `inventory`, `convert`, `verify` subcommands as specified in the shared design. Multiple
   explicit `--source` roots, `--dest`, `--dry-run`, `--resume`, report path, explicit root-to-machine
   mappings and `--layout agent|archive|backup` must have precise help/validation. Inventory is
   read-only; dry-run validates and estimates required output space without creating output files.
   Require an empty destination or the same converter's resumable journal/receipts, never a live
   evidence tree. Refuse source/destination overlap, symlink escapes and active/changing inputs.
3. Discover supported content by magic/schema, not suffix or filename alone. Handle worker trees,
   archive/session directories, copied SSH backup `data/archive`, historical `history/` versions,
   copied pre-upgrade snapshots and arbitrary explicitly supplied directories/loose files.
   Recognize but do not import `.partial`, `.fleet-part`, writer tails or unrelated configs/CA/keys.
   Do not assume a `seg-*.fev` file is new binary: old fixtures/backup names may be arbitrary.
4. Verify source manifest size/digest/root when present and compare logical input/output record
   streams, including values/order, exact times, trimmed prefixes, full-payload hashes and unknown
   extension fields. No sampling/filtering/re-trimming. Recompute new physical segment/session
   roots and preserve original root algorithm+digests and the old-to-new mapping. Preserve original
   identity so main/agent/backup copies converted separately remain reconcilable and nonduplicated.
   Rebuild a converted session root by mapping its original ordered `SegmentSHA256s` entries to
   converted digests in that exact order. If codec budgets roll one source into multiple parts,
   each source entry maps to its ordered converted-part digest sequence; flatten those sequences
   in original entry order, retaining repeated source entries. Derive stable part identities from
   source logical identity, conversion settings/version and part ordinal so converted replicas
   agree. Receipts retain one-to-many mappings and all packet order/counts; never raise hard format
   limits or drop records to force one-to-one mapping. Archive time/filename sort is not capture order. Missing
   or ambiguous mappings/order are unverifiable, not guessed. Test a regressed agent clock.
   Own the final legacy-versus-converted logical deduplication handoff from T-0104. Only a
   complete, verified source-to-ordered-parts mapping with every referenced physical part
   present may suppress an original legacy offer or select the converted representation in
   ordinary browsing/export. Keep originals on disk; partial/unverifiable mappings must not
   acknowledge coverage, hide the only complete representation or double-count overlapping
   representations. Test an old agent offering its original after main conversion, converted
   agent/main replicas, mixed inventories and an interrupted multipart publication. Re-audit
   T-0106 metadata consumers so every path uses the same representation selection; request
   additional existing-file touches before changing any bypass. Do not equate equal filenames
   or one matching part with complete logical coverage.
5. Loose segment with missing machine: require explicit mapping before active import; missing
   session/command stays unknown. Preserve multi-session segments with deterministic mixed storage
   key and record order. Session-only metadata survives absent packets. Do not invent command,
   machine, capture policy, clock offset, unavailable payload or unknown dropped counts. Missing
   segments/ordering make source-root verification partial, never falsely verified.
6. Preserve conflicting backup versions by source-root/history namespaces and digest; identical
   content may be deduplicated only with receipts retaining every source path. Same basename with
   different bytes must not overwrite/merge. History hash suffixes and original `meta/index.json`
   remain original: produce a new independently verified restore set, not a secretly rewritten
   historical backup. Preserve safe permissions and report ownership restoration requirements.
   History is per-file replacement history, not coherent snapshot directories. Resolve each
   selected manifest's references by original relative path+expected digest across both `data/`
   and `history/`; include unchanged objects found only under `data/`. Missing digest matches are
   reported, never substituted by the latest object. Require an explicit binary selection plan
   for historical manifest versions and preserve each conflicting selection separately.
   For `--layout backup`, write `DEST/restore-sets/<selection-id>/fleet-control-backup/data/archive/`
   and regenerated bookkeeping in `meta/`, compatible with the existing backup restore entry point
   using that selected set as the synthetic remote root. This is evidence-only, without CA/config.
   Receipts/journals are outside `data/`; permitted non-evidence backup bookkeeping may be JSON.
7. Stream with bounded memory/concurrency and space checks. Atomic binary `.part` publication and
   binary resumable journals/receipts make interruption, ENOSPC and rerun safe. Sources are always
   read-only, including explicit convert mode; no in-place/remove-source option in this task.
   Evidence/manifests/indexes/session records/provenance are binary, plus a short human text summary;
   only unrelated backup bookkeeping has the JSON exception above. No JSON evidence intermediate/cache.
8. Every file gets converted/verified/unchanged/unsupported/corrupt/missing/partial/needs-mapping
   status. Exit 0 only for the requested complete verified result (inventory itself may report
   problems without converting); define separate nonzero codes for partial/errors and cancellation.
   Salvage is explicit, produces marked incomplete output and cannot satisfy normal verification.
9. Add synthetic end-to-end fixtures and `scripts/test-evidence-converter.sh`: both storage layouts,
   standalone segment/session, no manifest, metadata-only session, mixed-session old segment,
   two backup generations with collisions, old root algorithm, missing files, bad hashes, truncated
   records, unknown JSON fields with exact large numbers, future binary format, existing binary
   copy, symlink/path escape, changing input, ENOSPC, SIGINT/crash/resume and rerun. Hash the entire
   fixture source before/after; compare converted replicas and T-0106 exports for logical equality.
   Include a historical manifest referencing one history-only and one unchanged data-only segment;
   restore its converted set through the actual backup restore service with a fake remote, open
   the restored binary archive and compare explicit exports. Do not equate conversion with restore.

Deliver operator README/help with discovery, mapping, inventory/dry-run, conversion, verification,
partial-source handling and manual activation/rollback examples using placeholder paths only.
Do not run it on the operator's actual files in this task. T-0108 publishes executable assets.

## Out of scope
No live source discovery, scanning `/`, server/agent restart, automatic activation, SSH login,
credential access, file deletion, CA/config migration, compression promises or production data.
No changing original backup histories/indexes. No reproduction of missing raw payload/metadata.

## Done means
- Script + standalone converter handle the enumerated trees and loose files using the final shared
  layout; a verified output is usable by new agent/server readers without JSON evidence storage.
- Fixture sources are byte-identical before/after; separate output, provenance, conflicts, partial
  verification and required identity mappings are explicit and repeatable. Crash/resume/rerun works.
- Logical record/session values and export results match, including unknown extensions and old
  roots; no false completeness and no duplicate logical captures after separately converting replicas.
- New utility/fixture tests plus server/agent groups, vet and reproducible build pass. No real data touched.

## Facts this brief relies on
- Agent storage root: `internal/capture/capture.go:17`; NDJSON segment names:
  `internal/capture/segments.go:329`.
- Durable session filenames hash the ID and store JSON: `internal/capture/session_manifest.go:78`,
  `internal/capture/session_manifest.go:89`; metadata can load without raw files:
  `internal/capture/session_manifest.go:126`.
- Server files segments under machine/session: `internal/evidence/archive.go:212`.
- Backup `data/history/meta` layout and additive history semantics: `internal/backup/backup.go:17`,
  `internal/backup/backup.go:81`; restores verify staged bytes: `internal/backup/restore.go:166`.
- History replacement uses independent path+old-digest files: `internal/backup/backup.go:758`;
  restore enumerates only `RemoteDataDir`: `internal/backup/restore.go:82`.
- Upgrade preserves/excludes active archive: `deploy/upgrade-server.sh:635`.
- Schema migration can create a copied data backup: `internal/migrate/migrate.go:406`.

## Notes for the doer
Read AGENTS.md, enforced rules, D-0002/D-0006, shared design and merged codec/reader specs. New
files are free; existing archive/store/schema scope is limited to the migration handoff, and
other existing-file touches must not broaden silently. No installation or real-data run
is authorized. Stop on hook refusal, append log + wf footer, commit the utility/tests/docs within
scope; supervisor handles whole-suite trial merge and publication through T-0108.
