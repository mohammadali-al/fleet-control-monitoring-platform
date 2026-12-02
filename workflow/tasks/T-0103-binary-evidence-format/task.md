---
id: T-0103
title: binary-evidence-format
state: running
touches: [go.mod, go.sum]
tests: [agent, server]
after: [T-0100]
shares: {}
model: {claude: "opus high"}
operator_check: "Review the format specification and synthetic size/CPU measurements; confirm all existing evidence fields and legacy session-root semantics round-trip without loss. Runtime writing remains disabled."
---

## Why
Packet records are currently NDJSON with text addresses/hashes and base64 payloads. The operator
wants versioned binary evidence on agents, server and backups, extensible without rewriting old
archives. Establish one shared, bounded codec before changing writers or consumers. Contract:
`workflow/design/binary-evidence-storage.md`; this task does not enable a new runtime format.

## What to build
### Backend library and format specification; no frontend

1. Add a shared evidence-format package with no dependency cycle on capture/evidence/channel.
   Pin maintained pure-Go CBOR and Zstd dependencies compatible with the repository's Go version
   and CGO-disabled Linux/Darwin targets; record licenses and decoder-limit choices.
2. Before implementation, write this task's `review-1.md` with the exact on-disk contract, stable
   numeric field registry and file diagrams. Supervisor reviews it before golden bytes are fixed.
   Specify `.fev` magic/container major/minor, independent record schema, codec IDs, bounded lengths,
   byte order, independently decodable Zstd frames, index/footer offsets and checksum domains.
   Specify binary `manifest.cbor` and `session-<sha256(session_id)>.cbor` metadata layouts.
3. Use CBOR numeric keys, enum codes, useful flag masks, binary addresses/digests/payloads, exact
   integer ports/timestamps/deltas and segment-level shared session metadata. Preserve every
   current Record and SessionManifest field, absent-vs-zero, IPv4/IPv6 family, ICMP and record order.
   Do not add sub-byte complexity just to pack a single byte more tightly.
4. Stable IDs are never reassigned. Optional additions may be skipped by old readers and retained
   as extensions when re-encoding; critical unknown fields, unsupported codecs/major versions and
   invalid enum values fail explicitly. Include an escape/extension rule for future protocols.
   Define missing defaults without turning unknown into zero. Publish the reserved/retired IDs.
5. Provide streaming writer/reader, bounded metadata-only reader and legacy record adapters for
   explicit export/conversion. Metadata-only APIs cannot open/decompress packet blocks. Define
   source and converted physical digests, logical object identity and versioned session-root
   algorithms; preserve legacy hex-concatenation roots as original provenance.
6. Design summary/index records for membership, exact session counts/payload totals/time bounds,
   drops, capture policy/completeness and flow tuples. Specify exact supported report query
   semantics and bounded-memory/disk index construction; no implicit packet scan for finer queries.
   Require enough summaries to preserve report counts currently computed from packet records.
7. Test synthetic golden fixtures: full/trimmed/empty payload, all fields, IPv4/IPv6/ICMP, several
   sessions, unknown optional/critical fields, retired IDs, legacy schema 1/2, bad lengths, corrupt
   blocks, truncated tail and future major/codec. Fuzz parsers for bounded allocations/CPU and no
   panic; determinism and portable golden hashes must hold. Add baseline encode/decode benchmarks.

## Out of scope
No live writer/receiver activation, kernel capture changes, transport, panel, converter CLI,
production data, signatures, retention/pruning, sampling or release/deployment edits. Do not edit
AGENTS.md, workflow rules, other task state or the older timeline design.

## Done means
- Reviewed schema/field-ID registry and reproducible golden fixtures describe the same format.
- Logical record/session values and unknown optional metadata survive round-trip; no JSON/base64
  evidence output. Metadata reads perform zero packet-block decompressions.
- Size/CPU/RSS limits, corrupt/truncated/future-version behavior and root-hash semantics are tested.
- Existing runtime behavior is unchanged; agent/server groups, vet and reproducible build pass.

## Facts this brief relies on
- Packet fields, default 4096-byte payload head and schema 2: `internal/capture/records.go:30`,
  `internal/capture/records.go:63`.
- Record JSON write and NDJSON filename: `internal/capture/segments.go:241`,
  `internal/capture/segments.go:329`.
- Manifest compression flag is only `none`: `internal/capture/manifest.go:18`.
- Session root currently hashes concatenated hex digests: `internal/capture/session_manifest.go:58`;
  session filename hashes the session ID: `internal/capture/session_manifest.go:78`.
- Agent builds are CGO-off on Linux/Darwin amd64/arm64: `scripts/build-agents.sh:15`.

## Notes for the doer
Read AGENTS.md, enforced rules, D-0002/D-0006, the shared binary design and the cited source.
Use the isolated doer workflow when explicitly run; this request creates briefs only. Stop on
hook refusal. Fixtures only; never inspect real evidence/backups/CA. New code/spec/fixture files
are free; append log + wf footer and commit within touches. Supervisor owns later task state and
whole-suite trial merge. Re-audit line numbers after dependencies land.
