# T-0103 implementation and verification

2026-12-03. Replacement doer continued the existing `task/T-0103` worktree.
The reviewed container/schema registries, including accepted mode 3 `replica`,
are implemented without runtime callers or activation. No merge, trial merge,
push, deployment, production evidence, backup or credential access occurred.

## Measured synthetic samples

Host: Go 1.26.8, Linux amd64, Intel Core i5-13420H; `GOMAXPROCS=2`.
Each operation encodes/decodes 256 TCP/IPv4 records from one session, four UTC
seconds, one directional flow. All optional scalars are nonzero and both formats
omit empty `payload_head`. Empty payloads have the actual empty SHA256. The other
cases retain complete 4096-byte payloads under the same capture policy: repeated
`abcdefgh`, or independent pseudo-random bytes from seed 103. No trimming or
sampling creates the measured savings. The reviewer's requested three sample
comparisons are the measurement scope; no concurrency/cardinality capacity or
production throughput claim follows from them.

| Sample | NDJSON bytes | Plain CBOR bytes | Finalized FEV bytes | FEV index bytes | Scratch peak bytes | Scratch bytes written |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| Empty | 107264 | 39168 | 1833 | 1262 | 83031 | 83674 |
| Repetitive | 1511424 | 1089280 | 2749 | 1416 | 86216 | 87020 |
| High entropy | 1511424 | 1089280 | 1068325 | 1433 | 86223 | 87034 |

Plain CBOR is the deterministic expanded record map stream with a four-byte
length per record, without compression or context factoring. NDJSON matches
the existing field names, text addresses/hashes and base64 payloads. These are
record-stream baselines, not complete manifests. FEV size includes the complete
header, context tables, Zstd packet frames, metadata index and footer. Scratch
is transient binary index construction I/O, counted separately from stored bytes;
its peak includes simultaneously live input/output runs. All streams are removed
on close. The plain/NDJSON baselines have no metadata/scratch construction.

| Sample | Encode NDJSON ms/op | Encode CBOR ms/op | Encode FEV ms/op | Decode NDJSON ms/op | Decode CBOR ms/op | Decode FEV ms/op | Metadata open/query ms/op |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| Empty | 0.516 | 1.589 | 37.746 | 1.772 | 3.225 | 14.340 | 0.294 |
| Repetitive | 2.595 | 3.233 | 39.356 | 15.269 | 6.111 | 16.369 | 0.373 |
| High entropy | 2.779 | 3.275 | 47.798 | 13.492 | 4.388 | 19.730 | 0.356 |

Timing is benchmark elapsed time, not an isolated CPU hardware counter. NDJSON
and CBOR time record serialization/deserialization only. FEV additionally
validates fields/full payload hashes, constructs/reconciles summaries, hashes
framing, performs scratch file I/O and checks the finalized container. Metadata
open/query validates the index and reads totals without reading packet bytes.
These differing responsibilities make a raw CPU ratio misleading. The five
iterations provide a reproducible baseline, not a statistical performance study.
The raw ns/op, cumulative allocation B/op and allocs/op are in
[`measurements.txt`](measurements.txt). Allocation totals are not live memory.

Peak process RSS was measured separately with GNU `/usr/bin/time -v` around the
already compiled test executable, selecting each FEV encoder benchmark, five
iterations, a fresh process per sample. This excludes Go compilation but includes
test runtime, corpus generation, all three reference representations, one setup
FEV encode, compressor, heap/GC, summaries and scratch bookkeeping.

| Sample | Maximum RSS KiB | Process user CPU seconds | Process system CPU seconds |
| --- | ---: | ---: | ---: |
| Empty | 13856 | 0.25 | 0.03 |
| Repetitive | 51332 | 0.29 | 0.07 |
| High entropy | 50736 | 0.31 | 0.06 |

These process peaks are observations for this workload, not hard RSS limits for
all records, maximum windows, concurrent writers or high-cardinality summaries.
Component limits and conservative admission/roll checks are in `review-1.md` and
the package README. Two external-sort instances, merge heads, compressor and
caller-owned values add to process memory beyond one configured sort budget.

Reproduce from the worktree using a fresh user-owned run directory:

```sh
run_dir=$(mktemp -d /tmp/T-0103-measure.XXXXXX)
mkdir "$run_dir/go-cache"
GOCACHE="$run_dir/go-cache" go test -c -o "$run_dir/evidenceformat.test" ./internal/evidenceformat
cd internal/evidenceformat
GOMAXPROCS=2 "$run_dir/evidenceformat.test" -test.run='^$' -test.bench=BenchmarkEvidence -test.benchmem -test.benchtime=5x -test.count=1
GOMAXPROCS=2 /usr/bin/time -v "$run_dir/evidenceformat.test" -test.run='^$' -test.bench='^BenchmarkEvidenceEncode$/^entropy$/^FEV$' -test.benchtime=5x -test.count=1
# Repeat the RSS command with empty and repetitive; remove run_dir after use.
```

## Verification scope

Doer checks: codec/legacy tests including checked-in goldens; required agent and
server groups; `go vet ./...`; CGO-disabled `go build -trimpath ./...`; gofmt,
tidy and diff whitespace checks. Host tests use escalated normal sockets/netlink
against temporary fixtures. A sandbox-only module stat-cache write warning in
an earlier build was environmental; the final build/check exit statuses are
recorded in the log. No live agent/server was started.

Regression coverage retains nil-context handling after automatic block flush,
metadata/session/bin and observed packet-directory reconciliation, raw optional
context/root/page/row/document extensions, signed negative-second bin ordering,
conservative admission before accepting a record, and redundant endpoint text
omission. Fixtures cover full/trimmed/empty payloads, IPv4/IPv6/mapped IPv6/ICMP,
legacy schemas 1/2, absent/null/zero, large exact JSON numbers, durable empty
sessions, original root order/repeated digests, unknown critical/retired IDs,
bad lengths/checksums/windows, concatenation/dictionaries, truncation and future
versions/codecs. Metadata range tracing proves no packet reads. External sorting
is tested across 6000 rows, merge passes, cancellation and scratch cleanup.

Final review fixes validate record auxiliary IDs 22 (recursive typed legacy
object), 23 (unsigned source schema) and 24 (scalar lexemes consistent with the
known value), including when declared critical. Shared context attributes are
typed before record overrides can mask them. Expanded records reject structural
ID 19. The legacy DTO bridge explicitly rejects unrepresentable source schema.
Critical ID 0 requires an untagged array rather than null/tag coercion.

Bounded fuzzing found and fixed acceptance of a tagged schema-map root that
lost its tag on reencoding. `DecodeFields` now requires an actual map and exact
numeric key representation. The minimized input remains in
`internal/evidenceformat/testdata/fuzz/FuzzCBOR/4e5442859b0cf6db` using escaped bytes.
All six parsers are exercised individually with `-fuzztime=10s -parallel=2
-timeout=40s`, `GOMAXPROCS=2`, finite parser/work/row budgets and bounded input.
Execution counts and results are in `measurements.txt`. Finite fuzz runs are
regression evidence, not proof against every hostile input.

Supervisor-reported independent evidence (not doer reruns): actual Go 1.23.8
package/legacy tests and CGO-disabled codec builds for Linux/Darwin amd64/arm64;
all nine decoder provenance hashes; Python 3.14 independent Zstd decode of the
three golden packet frames and their exact lengths/hashes; dependency isolation
of both runtime binaries; `wf lint`; and whole-project suite at production snapshot
`6204b669ba24bd4ca1a6a01d236b14aca4e134a63a223151dba880cf64b15fb3`.
That full-suite snapshot predates the final CBOR strictness changes. The parent
owns final independent whole-suite/reproducibility checks on the committed state.
The parent subsequently reran Go 1.23.8 codec/legacy tests (0.495s/0.024s) and all
four CGO-disabled target builds after both final CBOR strictness fixes: all passed.
No trial merge is authorized. Eight production decoder file hashes were also
compared by the replacement doer against the installed Go 1.26.8 source; the
installed toolchain lacks its root LICENSE file, so the ninth comparison relies
on the parent's independent provenance check. A direct unprivileged source fetch
was unavailable due sandbox DNS; no source files were changed.

Golden physical SHA256s remain:

```text
33f52ea0a42ebe1ba9381e188ecd4bebce849da13c3583f47e492ebd22276f79  all-fields.fev
a97c82ca200319906f71ef5ee5cc30071aef899cafac70f31cfce62d38c4b8c3  zero-session.cbor
bd5d3ef72dc7fb247d71f2923deee1f584ad673998885e5ecdcbcab112adec37  manifest-1-false.cbor
a30727adde4cbec11af7512d9b44d0d7cd65ee9b26412425565793f186afb5ec  manifest-1-true.cbor
3d8699bf25ad4cd6cf62cc640f8f781bb15db8e5a5d8bed41834537fd021bae0  manifest-2-false.cbor
321524e0392ffe9d3b17d4eadb9e60166230b64bab2dca7224004d4bc6dcfaa6  manifest-2-true.cbor
```
