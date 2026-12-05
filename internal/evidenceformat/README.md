# FEV codec

Standalone, opt-in library; no runtime caller or storage default is changed.
The approved wire registry, byte diagrams and checksum domains are in
[`review-1.md`](../../workflow/tasks/T-0103-binary-evidence-format/review-1.md).
The supervisor approved mode 3 (`replica`) before the golden bytes were fixed.
[`results.md`](../../workflow/tasks/T-0103-binary-evidence-format/results.md)
records synthetic measurements and the verification handoff.

`NewWriter` accepts expanded `Record` values and a caller-owned `ScratchFactory`.
`Fields` distinguishes absent members, explicit CBOR null and present zero/empty
values. `Get[T]` reports presence and null separately. `NewFields`/`Fields.Set`
return construction errors. Record field 19 is structural wire state; callers
cannot supply it in an expanded record. Optional extensions retain raw bounded,
deterministic CBOR. Known fields are validated even when listed as critical.

`Append` returns `RollRequired` before accepting a record that exceeds its
conservative segment budget. A caller may finalize and retry that record in a
new segment. Other errors must be handled individually; partial output never
becomes finalized evidence. Call `Abort` on abandoned writers. `Finalize`
releases scratch streams and returns physical size/digests; the caller owns
fsync, atomic rename, directory sync, metadata publication and crash recovery.
This library does not implement filesystem recovery or runtime rolling.

`NewPacketReader` is for explicit export/conversion. `Next` preserves packet
order; `Finish` consumes any remaining records and verifies the finalized
container, packet directory and footer. Close abandoned readers. EOF from
`Next` alone does not establish a valid finalized file.

`OpenMetadata` retains a range-limited `ReaderAt` that permits only the header,
metadata region and footer. It never opens/decompresses packet blocks. Queries
support all-time session counts/bytes, whole-second half-open windows and
windows proven wholly inside/outside session bounds. Finer overlapping windows
return `UnavailableGranularity`. `UnionFlows` externally merges exact directional
flow identities across segments; summing segment flow counts is incorrect.
Metadata integrity is separate from packet/full-file integrity. `VerifyOpaque`
hashes stored bytes without decoding when explicitly requested.

`WriteManifest`/`ReadManifest` and `WriteSession`/`ReadSession` operate on bounded
pages. Session documents survive independently of packet files and include
zero-record sessions. The `legacy` subpackage provides explicit conversion
iterators and checked in-memory DTO bridges; it does not persist JSON. Its
metadata iterators require seekable input for bounded passes. `ToLegacyDTO`
rejects binary extensions and externally supplied record `source_schema` that
the DTO cannot express. Original session digest ordering, repetitions and the
legacy lowercase-hex-concatenation root algorithm remain authoritative.

Limits default to a 1 MiB block target, 4 MiB decoded block/window, 5 MiB stored
block, 1 MiB record/page, 256 KiB metadata row, 64 KiB context table/256 contexts,
16,384 records/block, depth 16, 256 map pairs, 16,384 array elements, 256 MiB
index, 8 MiB per external-sort instance, fan-in 16 and 512 MiB scratch budget.
Total file/work/row budgets and cancellation bound streaming operations.
These are component/interoperability bounds, not a process RSS guarantee.
The writer uses two sort instances; the Go heap, compressor, merge buffers and
caller-owned values add memory beyond a sort's configured budget. Callers may
lower limits and must make explicit decisions on `LimitExceeded` or roll errors.

Dependency pins/licenses: `fxamacker/cbor/v2` v2.9.6 (MIT), its transitive
`x448/float16` v0.8.4 (MIT), and encoder-only `klauspost/compress` v1.18.4
(BSD-3-Clause core). The latter module remains visible as affected by
GHSA-fpmh-frq8-7rj8 in module scanners; application code never calls its decoder.
Decoding uses the unchanged private Go 1.26.8 stdlib snapshot, with its BSD license
and all nine source/license hashes in
[`PROVENANCE.md`](internal/stdzstd/PROVENANCE.md). The outer guard rejects
dictionaries, excessive windows/content, concatenation and invalid framing
before bounded decoding. The decoder update procedure is recorded there.

Reproduce the portable goldens with `go test ./internal/evidenceformat/...`.
Intentional regeneration uses `FEV_UPDATE_GOLDEN=1` and requires reviewing byte
and hash changes; normal tests compare checked-in fixtures unchanged. Run the
six fuzz targets individually with finite `-fuzztime`, `-parallel` and timeout
limits. `BenchmarkEvidenceEncode` and `BenchmarkEvidenceDecode` compare the
same retained-payload policy using generated fixtures only. CPU baseline scope
and metadata/scratch overhead are explicit in the results; `B/op` is cumulative
allocation, never peak RSS. No real evidence, backups or credentials are inputs.
