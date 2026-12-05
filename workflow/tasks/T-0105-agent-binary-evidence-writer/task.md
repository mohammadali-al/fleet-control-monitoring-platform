---
id: T-0105
title: agent-binary-evidence-writer
state: running
touches: [internal/capture/capture.go, internal/capture/capture_live.go, internal/capture/capture_other.go, internal/capture/segments.go, internal/capture/records.go, internal/capture/manifest.go, internal/capture/session_manifest.go, internal/agent/worker.go, internal/agent/config_apply.go, internal/agent/evidence.go, internal/config/config.go, internal/config/testdata/sample.json, internal/evidenceformat/writer.go, internal/evidenceformat/compression.go, internal/evidenceformat/record.go, internal/evidenceformat/reader.go, internal/evidencestore/store.go]
tests: [agent, server]
after: [T-0104]
shares: {}
model: {claude: "opus high"}
operator_check: "With binary writing explicitly enabled against a compatible synthetic receiver, commands produce only .fev segments and binary manifests/session records; restart recovery, simultaneous sessions and disk pause preserve data without a JSON spool."
---

## Why
Replace per-packet JSON encoding with the reviewed CBOR/Zstd writer and binary metadata while
preserving current capture semantics and durable T-0100 session records. Storage reduction must
not be achieved by silently capturing less. Contract: `workflow/design/binary-evidence-storage.md`.

## What to build
### Backend capture/storage and configuration; no frontend

Before implementation, write `contract.md` and obtain supervisor review of the exact native
record/session mapping, configuration defaults/ranges and resource bound across capturer
generations, first-activation/offline/downgrade transitions, and durable publication/recovery
state machine. Name each journal/tail/manifest boundary, what remains readable after a failure,
how identical retries complete publication, and which loss counts are unknown. Include the
synthetic fault-injection plan. Reuse reviewed storage/capability APIs rather than creating a
competing manifest or packet parser. Supervisor approval is part of the existing task workflow;
no operator permission question is needed for routine implementation choices.

1. Connect the T-0103 writer to per-session capture. Write only binary blocks and binary temporary
   files on the new path, with binary machine/session metadata and finalized summaries for T-0104.
   No NDJSON, base64 payloads, decoded caches or full uncompressed staging files.
2. Compute membership, exact record/payload-byte totals, ordered hashes/roots, time bounds and
   required flow-index metadata while records are in memory. Persist command/user/host/mode,
   maneuver/run/item/replica and clock fields for every captured session. Keep unset clocks honest.
   A zero-packet session still gets its durable Tier-0 metadata. Preserve full-payload hashes and
   the current payload-prefix policy; never replace the full hash with the prefix hash.
3. Add validated storage settings for format feature gate, compression level, target block bytes,
   segment age/physical-byte limit and bounded concurrency/buffering. Document exact defaults,
   allowed ranges and memory bound for concurrent sessions. Default Zstd level 1; retain current
   segment age/size and disk guards with specified maximum block/record overshoot. Include fields
   in zero/default detection and pushed agent_capture config; invalid settings fail clearly.
4. Require compatible receiver/storage capability before initial activation. After activation,
   disconnected captures may continue locally; if the receiver is downgraded, retain unsent binary
   objects and report incompatibility. Never create an automatic JSON fallback. Roll at session
   boundaries for config changes so a finalized segment has one unambiguous codec/policy.
5. fsync/rename/directory-sync then publish manifests; concurrent sessions must not lose entries.
   On recovery, inspect binary writer journals/unfinalized tails only, recover complete blocks and
   report incomplete/lost tail records without claiming completeness. Never scan finalized packet
   bodies at normal startup. Track queue overflow, kernel drops, disk pauses and recovery losses
   separately and propagate completeness status into metadata and logs.
6. Existing command execution/cgroup attribution and best-effort behavior remain: a capture failure
   logs clearly and does not fail the command. Do not change packet filters, sampling, retention
   or trim defaults. Keep existing legacy files untouched and readable by later export/conversion.
7. Tests cover two interleaved sessions, long-lived rolling, no-packet session, orderly stop,
   kill/restart mid-block/index publication, disk-full/write/fsync failure, compression failure,
   backpressure, incompatible receiver and configuration push/update. Assert zero new JSON evidence
   paths on the binary path; compare logical records against synthetic legacy capture output.

## Out of scope
No broad kernel capture rewrite, sampling/filtering, data deletion/prune, existing-tree conversion,
automatic fleet-wide activation, UI/export implementation, live hosts or release changes. Release
activation is T-0108, after all readers, conversion and benchmarks pass.

## Done means
- Enabled new captures write only the final binary layout and retain all current logical evidence.
- Bounded resource usage, crash-safe publication, honest drops/completeness and durable metadata
  are demonstrated. T-0104 ingests output without decoding packet blocks.
- Legacy inputs are untouched; defaults remain gated. Agent/server groups, targeted race checks,
  vet and reproducible multi-platform builds pass.

## Facts this brief relies on
- Per-session capture hooks and command metadata: `internal/agent/worker.go:296`,
  `internal/agent/worker.go:324`.
- JSON record writing and segment roll/finalize: `internal/capture/segments.go:241`,
  `internal/capture/segments.go:318`, `internal/capture/segments.go:346`.
- Capture policy/default-zero settings: `internal/config/config.go:312`,
  `internal/config/config.go:334`; config application: `internal/agent/config_apply.go:107`.
- Session manifest persistence/root: `internal/capture/session_manifest.go:58`,
  `internal/capture/session_manifest.go:86`.

## Notes for the doer
Read AGENTS.md, enforced rules, the shared binary design and reviewed predecessor format/receiver specs. Re-audit
facts after dependencies. Use synthetic packet sources/filesystems only; real data is off-limits.
Run the isolated doer workflow when instructed, stop on hook refusal and append log + wf footer.
Supervisor owns state, whole-suite trial merge and eventual activation. No simultaneous edits
with the adjacent tasks in this serial dependency chain. While merges are withheld, inherit the
reviewed predecessor branch as documented in `workflow/design/binary-evidence-execution.md`.
Preflight scope includes the codec writer/compression files because T-0103 currently fixes
compression level 1 internally. Expose bounded configuration without changing the level-1
default or existing portable golden bytes. Any recovery API must keep finalized packet reads
out of normal startup; journal/tail recovery is the explicit limited exception.
`record.go` scope permits only the pre-activation native correction for attribution field 14:
the field must be present, but explicit null represents a legitimately unresolved source-IP
attribution. Packet endpoints remain required nonnull valid IPs; do not fabricate an address
or switch packets into legacy mode. Add a mapping/validation regression for known versus null.
`reader.go` scope permits factoring the existing guarded block/record parser for bounded tail
recovery. Do not retain all expanded records in a block: dictionary expansion can exceed the
governed memory reservation. Validate a bounded raw block before emitting its records; a corrupt
last record must not leak an accepted prefix of that block. Recovery reader and output writer
scratch use one aggregate reservation. Keep ordinary decoding strict and golden bytes unchanged.
Read `preflight-audit.md` for source-buffer scope, configuration retry semantics, shared
capture-generation resource limits and durable session-start recovery requirements.

`internal/evidencestore/store.go` scope permits factoring the existing session transaction to
accept a private dependency validator, for a worker-local native publication API. New/pending
objects still receive full physical verification. Previously verified immutable objects use
bounded durable local receipts plus current manifest claims and local file-change checks;
normal rolls and restart replay must not rehash closed packet bodies. Receipts are local
verification caches, never network/import authority or semantic evidence identity. Missing or
changed receipts fail explicitly as revalidation-required, retain journals/data, and never
trigger an automatic startup scan. Public network/archive CommitSession remains fully verified.
Cover roll/restart old-body read rejection, receipt failures, changed files and exact replay.
