# T-0103 implementation review

2026-12-03. Review of `task/T-0103`, frozen at
`b99f980303a246ae78d555516b9efe317b5bd45f` (implementation `abe43cc`), in its
isolated worktree. This review does not
authorize a merge. The operator explicitly requires approval before any merge;
no trial merge, main merge, push or runtime activation was performed.

## Scope and contract

The implementation adds the standalone `internal/evidenceformat` package, its
legacy adapters, fixtures and specification, plus pinned module dependencies.
The format contract was reviewed before its golden bytes were fixed; see
`supervisor-format-review.md`. Neither application dependency graph reaches the
codec or its new dependencies. Capture, transport, archive and deployment code
remain unchanged. Conversion of existing files belongs to T-0107.

The decoder is the licensed private Go stdlib copy, with all nine provenance
hashes independently verified. The older klauspost module is used for encoding
only; its decoder advisory remains visible to dependency scanners. This review
does not claim a clean vulnerability scan.

## Independent checks

- Host Go 1.26.8: `env GOCACHE=/tmp/T-0103-go-cache scripts/test.sh` passed the
  complete project suite, including both applications and the new codec/adapters.
- Official Go 1.23.8 container: codec and legacy tests passed after the final
  CBOR tag/critical-field fixes. CGO-disabled codec builds passed for Linux/Darwin
  on amd64/arm64 against that same source snapshot. Final commits only added
  completion documentation after those checks.
- Python 3.14/libzstd independently decoded all three packet frames in the fixed
  four-record golden fixture. Stored-body hashes, frame-header hashes, decoded
  lengths and the checked-in full-file SHA-256 matched.
- `go list -deps` confirmed that neither application links this package or its
  new dependencies. `scripts/wf lint T-0103` passed; the doer's brief is unchanged.
- Existing fact locations shifted slightly, but the schema-2 payload policy,
  NDJSON writer, legacy compression marker, ordered hex-concatenation session
  root and hashed session filename assumptions still hold.

Reviewed regressions cover automatic block rolling, admission before file/index
limits, growth of merged summary rows, observed packet-directory reconciliation,
session/time-bin consistency, chronological negative time bins, unknown optional
context/page/row fields, and malformed known auxiliary fields. Metadata-only
access tracing excludes packet ranges; finer unavailable queries do not scan
packets. Full payload hashes and trimmed-prefix limitations remain distinct.

## Doer evidence and measurements

Reviewed the doer's completion log, raw measurements and results. Agent/server
groups, vet and CGO-disabled builds passed. Six ten-second fuzz runs passed after
fixing tagged schema-map acceptance; the minimized regression input is retained.
All code changes are new package/task files plus the declared go.mod/go.sum
touches. The doer brief is unchanged and the task worktree is clean.

The 256-record empty/repetitive/high-entropy workloads retain identical payloads
across formats. Finalized FEV sizes were 1833/2749/1068325 bytes versus NDJSON
107264/1511424/1511424 bytes (approximately 98.3%/99.8%/29.3% smaller). Measured
fresh-process RSS was 13856/51332/50736 KiB, including corpus and reference-format
buffers. These are synthetic observations, not production savings or worst-case
RSS guarantees. No real evidence or backups were used.

Encoding the fully validated container and summaries took 37.7–47.8 ms per 256
records on this host. The record-only JSON baseline took 0.52–2.78 ms and performs
less work. This foundation establishes correctness and measurements; it does not
establish acceptable runtime capture throughput. Later writer/rollout tasks must
assess that cost before activation. Allocation totals are separate from peak RSS.

## Final acceptance

The second independent full project suite passed after all production-code fixes.
Two successive `scripts/build.sh` runs at the frozen commit produced identical
SHA-256 digests for all six binaries; HEAD and tracked worktree contents stayed
unchanged during verification:

| Binary | SHA-256 |
| --- | --- |
| fleet-server | `3440fa2b2e4919790f8c895ff08f9b485759cce6c0e110006270e25e8c677456` |
| fleet-agent native / linux-amd64 | `ef9f9dba4b6e10a0247030aba859b3f6d4ea83edaf760f48f6ba055ebdf9b80b` |
| fleet-agent linux-arm64 | `8ba7cc0fc5b3fee9607a54b620bc89c88f8ed9facc58d1be5b98c66e0e8a4328` |
| fleet-agent darwin-amd64 | `2ce159013098f46f9badcdc2757a5dc8e30349533d7e3e510172e4d0172b9cfd` |
| fleet-agent darwin-arm64 | `b68b716d02faec648c89beb55de812128c8bc7f84a32bc783ec009bb9e0c807d` |

Ready for operator review. A clean integration merge remains untested until the
operator authorizes that operation. No merge or push is part of this acceptance.
