# Binary evidence storage, transport and offline conversion

Status: **approved direction; format details require T-0103 review**. Operator request,
2026-12-02. This note specifies tasks; it does not claim implementation or measured savings.

## Contract

New packet evidence stays binary and compressed on workers, main server and backup copies.
There is no persisted JSON/NDJSON packet mirror, JSON spool, decoded export cache or automatic
conversion back to JSON. Evidence manifests, session records and conversion receipts are binary
too. Application configuration, unrelated backup indexes, HTTP control messages and ordinary
service logs may still use JSON: they are not stored packet evidence.

Normal runtime opens/decompresses/deserializes **packet records only for an explicit operator
export** (PCAPNG, CSV or JSON). Reading the small binary metadata/index is allowed for browsing,
counts, reports, integrity checks and placement. Hashing opaque compressed file bytes is allowed.
Encoding records at capture, recovering an unfinalized writer after a crash, and the explicit
offline converter's validation are necessary exceptions; none writes decoded JSON evidence.
The converter is an operator-invoked migration, never a startup scan of all packet files.

This changes the existing packet-preview behavior: ordinary Evidence page loads and report
generation must not read packet blocks. Packet details are obtained through explicit export.
There is no background decompression for preview, attribution, statistics, backup or restore.
The existing page's new metadata/export interaction needs a sample before its UI implementation.

## Storage format to specify and implement

1. A versioned `.fev` container: magic, independent container major/minor, logical record schema,
   codec identifiers, bounded header/record/block lengths, and an immutable finalized footer.
   Use CBOR records and independently decodable Zstandard blocks; default compression level 1.
   Specify exact framing, ordering, endianness, limits, index offsets and validation in T-0103.
   CBOR is the extensible record encoding, not an instruction to invent a per-field bitstream.
2. Stable numeric field IDs; numeric protocol/mode enums; packed flags where useful; binary IPv4/
   IPv6 addresses, ports as integers, timestamps as exact integer nanoseconds/deltas, SHA-256 as
   32 bytes, and payloads as bytes (no base64). Preserve address family, absent-vs-zero fields,
   ICMP type/code, original lengths, trim status, source attribution and all session/run IDs.
   Share repeated session metadata within a segment. Preserve captured packet order.
3. Optional additions use new IDs; retired IDs and enum codes stay reserved forever. Readers skip
   unknown optional fields but preserve them when copying/converting. Unknown required features
   or major versions fail explicitly; no silent zeroing, loss of precision or reinterpretation.
4. Binary metadata uses `manifest.cbor`, `session-<sha256(session_id)>.cbor` and a rebuildable
   segment summary/index. The session-ID filename hash keeps its current safe-name semantics.
   Put segment index information in the finalized container/footer unless a sidecar is justified
   in T-0103; any required sidecar has its own size/hash and is committed with its segment.
5. Session/segment summary metadata is computed **while encoding**, not reconstructed by packet
   scans at ingest. It includes session membership, record/payload-byte counts, time bounds,
   capture policy, drops and completeness, plus flow-key summaries needed by current reports.
   Exact union semantics for flows must survive segment boundaries. Define supported query
   granularity; a query finer than the index supports says unavailable, never guesses zero or
   reads packet blocks implicitly. Metadata growth and any flow-index spill must be bounded and
   included in benchmarks. Session metadata survives even when no packets were captured.
6. Preserve current full-payload SHA-256 and trim semantics, even when only a prefix is stored.
   Container/index hashes cover exact persisted bytes. Version and document session-root hashing.
   Existing roots hash concatenated hexadecimal segment hashes; storing hashes as binary must
   not silently change that legacy algorithm. Converted roots refer to new physical bytes and
   retain the original roots and old-to-new digest mapping as provenance. Hashes prove integrity,
   not an agent signature or authenticity; signing is outside this batch.
   For conversion, the original session record's ordered `SegmentSHA256s` list is authoritative:
   replace each old digest with its converted digest in that exact sequence. Never infer root
   order from a timestamp-sorted archive or filenames (clocks can regress). Missing or ambiguous
   source ordering/mappings makes root verification explicitly unavailable.

Suggested final layout (base directory remains configurable under D-0006):

```text
worker: <base>/evidence/<machine>/
          manifest.cbor
          session-<session-id-hash>.cbor
          seg-<unique-id>.fev
server: <base>/archive/<machine>/
          manifest.cbor
          session-<session-id-hash>.cbor
          <session-storage-key>/seg-<unique-id>.fev
backup: fleet-control-backup/data/archive/...  # same finalized bytes as main
        fleet-control-backup/history/...       # old versions retained, never rewritten silently
```

Legacy segments containing several sessions keep their record order and explicit membership;
use a deterministic `_mixed-<source-digest>` storage key, or `_unattributed` for unknown identity.
Do not split, drop or merge packets just to fit the usual one-session path. Missing machine
identity requires an operator mapping before a file can become an active archive object.

## Performance and reliability

- Bounded record batches and buffers, configurable block target, segment byte/age limits,
  compression level and worker count. Compression level 1 and one compressor per active writer
  are initial candidates, subject to measured CPU/memory under concurrent sessions.
- Compress during binary block writing; never stage JSON or a complete uncompressed export.
  Roll on physical compressed bytes and age, with explicit per-record/block overshoot bounds.
- Temp/binary-part files, fsync, atomic rename, fsync directory, then atomic metadata publication.
  Closed blocks survive crash recovery; an incomplete tail is identified and counted, never
  advertised as complete. Finalized objects are immutable.
- Sync compressed bytes unchanged, resume by stored-byte offset and object digest, verify before
  commit, then acknowledge. Metadata is transferred and committed consistently with its objects.
  Session metadata has independent version/digest acknowledgments and retries, even for zero-packet
  sessions or session finalization after every segment was already acknowledged.
  Do not transcode on main or backup. Use bounded negotiated binary chunk frames to avoid base64
  for capable peers; JSON control envelopes may remain. Keep mTLS and identity/admission checks.
- Preserve existing 80% warning/90% pause defaults and best-effort capture behavior. Unlimited
  retention remains the default. This batch does not delete evidence, change the existing
  cold-tier/prune contract, add signing/S3, or promise the earlier estimated 30-60% reduction.

## Compatibility and rollout

Readers/receiver capability ship first. New storage writing stays behind an explicit feature
gate until server sync, metadata UI, exports, converter, packaging and benchmarks pass.
Capability negotiation must distinguish transfer framing, storage schema and compression.
New objects are never offered to an old receiver as if they were NDJSON. Hold them locally and
report incompatibility; require a compatible receiver before enabling new capture on a worker.
An old agent's JSON objects may be retained byte-for-byte as **legacy** during transition; mark
missing metadata as unknown and require explicit offline conversion for complete metadata-only
browsing. No ingest-time packet scan or automatic legacy-to-binary conversion is permitted.
Explicit session-filtered export must include legacy objects with unknown membership as candidates
and filter their decoded records; if it cannot establish a complete result, return a clear
conversion-required/incomplete result rather than silently exporting zero records.

Once the batch is enabled, new capture and its archive/backup copies are binary. Existing JSON
is removed from the **active selected layout** only by an explicit, verified operator migration;
read-only original sources and historical backups remain intact. Downgrade may require disabling
new writes and selecting the preserved legacy tree; never claim an old binary can read `.fev`.

T-0100's durable session metadata must be preserved. T-0102 is a pre-existing draft for carrying
that metadata and command text to main/export: T-0104 depends on it and must re-audit its landed
interfaces instead of implementing a competing session schema. No cold-storage task IDs are
reserved here; the older timeline design explicitly assigns those by name at creation.

## Offline conversion tool contract

T-0107 supplies a standalone Go converter plus `scripts/convert-evidence.sh`, packaged for
operator use without starting Fleet or requiring Python/system zstd. The wrapper invokes the
packaged converter, not a second hand-written codec. Proposed CLI (final names fixed in T-0107):

```text
convert-evidence inventory --source PATH [--source PATH ...] --report REPORT.cbor
convert-evidence convert --source PATH [--source PATH ...] --dest EMPTY_DIR --dry-run
convert-evidence convert --source PATH [--source PATH ...] --dest DIR --resume
convert-evidence verify --dest DIR
```

- Supported inputs: worker evidence trees; main archive trees; copied backup `data/archive/`;
  additive backup `history/` versions; upgrade snapshots with evidence; arbitrary explicitly
  named backup directories; loose `seg-*` and `session-*` files. Accept a machine/session mapping
  file for loose sources, with explicit conflicts. Do not assume every `seg-*` is NDJSON or every
  `.fev` extension proves binary; identify by magic and validated schema/content.
- Inventory first. Traverse only explicit roots, never `/` or credentials/CA/unrelated files by
  default. Reject symlink/path traversal, source/destination overlap, active changing captures and
  unsafe IDs. No network access or live backup login: mount/copy or snapshot inputs first.
- Sources are read-only and are **never** renamed, rewritten or deleted. Write a separate output
  tree of the final layout, including binary manifests/session files/provenance. Re-running and
  resuming is idempotent by source identity+digest+format/config, not filenames alone. Never
  overwrite differing output. Preserve conflicting backup versions in separate namespaces.
- Verify legacy size/hash/root when available; preserve record values/order/payload prefixes,
  original/full payload hashes and exact timestamps. Compare decoded source and output streams
  during explicit conversion/verification; preserve unknown fields without a float round-trip.
  No sampling, new trimming, filtering or retention deletion during conversion.
- A session-only source remains a valid durable record; missing raw files are recorded as
  unavailable. A segment with no session/command metadata stays unknown. Never invent command,
  machine ID, clock offset, original full payload, complete session hash order or drop counts.
  Root validation with incomplete input is reported partial/unverifiable, not successful.
- Missing files, corrupt/truncated records, mismatched hashes, duplicate names with different
  content, partial files and unsupported schemas are individually reported. Salvage must be an
  explicit separate mode with loss counts; damaged data is never accepted as complete.
- Preflight output space (sources and output coexist), bounded memory/disk/concurrency, cancellation,
  crash resume, atomic metadata publication, stable receipt mapping each original path/digest to
  destination path/digest, counts, policy, verification status and unresolved files. Reports and
  journals are CBOR plus a brief text summary. Output creates no JSON evidence/cache files.
- Binary copies already in the target format are verified/copied, not recompressed needlessly.
  A historical backup's content-hash suffix/index describes its original bytes: do not rewrite
  the old history/index as though it describes converted bytes. Produce a new independent restore
  set and receipts without importing CA/credentials. History files are independent versions, not
  coherent generations: resolve every selected historical manifest reference by original relative
  path **and expected digest** across both `data/` and `history/`. Unchanged segments may exist
  only in `data/`; never substitute the newest same-name object for a missing referenced digest.
- Backup layout requires an explicit selection plan identifying manifest versions. For each
  selection, write `DEST/restore-sets/<selection-id>/fleet-control-backup/data/archive/...` plus
  regenerated non-evidence backup bookkeeping under `meta/`. This is an evidence-only restore set,
  not a complete Fleet/CA backup. Ordinary backup bookkeeping may be JSON; evidence/session/index
  files remain binary. Converter receipts/journals stay outside `data/`. The existing backup
  restore service reads `fleet-control-backup/data/`; test it against a synthetic remote rooted at
  a selected restore set, then verify the restored archive and an explicit export. Original
  historical bookkeeping is retained in the source; it is not copied as authoritative for new bytes.
- Activation is a documented operator step after successful verification with services stopped.
  Agent/main indexes and receipts must recognize migrated replicas as the same logical capture;
  avoid pulling both legacy and converted copies as duplicate evidence. Keep originals for rollback.

## Tasks and acceptance

| Task | Deliverable | Dependency |
| --- | --- | --- |
| T-0103 | Versioned CBOR/Zstd codec, binary metadata/index and golden compatibility fixtures | T-0100 |
| T-0104 | Opaque receiver/sync, mixed-version negotiation, byte-preserving backup/restore | T-0103, T-0102 |
| T-0105 | Agent binary writer, recovery, bounded lossless storage configuration | T-0104 |
| T-0106 | Export-only packet decoding; metadata-only panel/report paths and exports | T-0105 |
| T-0107 | Standalone offline converter/wrapper for active, backup and loose files | T-0106 |
| T-0108 | Packaging, safe rollout, docs and benchmark/integration release gate | T-0107 |
| T-0109 | Optional explicit capture filters/sampling profiles, disabled by default | T-0108; draft |

Core completion is T-0103 through T-0108. T-0109 is optional and is not required for lossless
binary storage. Retention pruning is separate, governed by the existing timeline/prune design.
Metadata-only enforcement covers Monitor's command packet counters and interval overlays, not
only Evidence and reports. Unsupported bins remain unavailable through API and UI (no `|| 0`).
Doers use synthetic fixtures only (D-0002); nobody inspects or converts real backups in this batch.
Supervisor runs whole-suite trial merges and reproducible builds. UI work also follows sample and
check-app review. Real-data conversion is not authorized by merely creating these task briefs.

Benchmarks compare existing JSON, CBOR alone and CBOR+Zstd on the **same records and capture
policy**: empty/tiny packets, repetitive payload, high-entropy/TLS-like payload, IPv4/IPv6,
high-cardinality flows and concurrent sessions. Include indexes/manifests, peak RSS, CPU, throughput,
drops, compressed wire bytes, export latency and disk bytes; report exact measurement conditions.
No fabricated average savings or lossy-vs-lossless comparison marketed as compression gain.

References: [CBOR, RFC 8949](https://www.rfc-editor.org/rfc/rfc8949.html),
[Zstandard](https://facebook.github.io/zstd/), D-0002, D-0006,
`workflow/design/evidence-timeline-and-prune.md` (cold-tier/prune remains separate).
