# T-0103 format proposal for supervisor review

Status: proposed contract, 2026-12-02. No implementation, fixed goldens, dependency edits,
runtime activation or benchmark results. This is the required design-review stop.
Container 1.0, record schema 1, metadata schema 1 and summary schema 1 are independent
version spaces. Legacy JSON record/manifest schemas 1/2 are NOT these binary versions.

## 1. Scope and package boundary

New package `internal/evidenceformat` owns neutral values, presence, registries, CBOR,
framing, streaming codec, metadata documents, bounded summaries and integrity helpers.
It imports standard library, CBOR and its private codec packages only. It MUST NOT
import capture, evidence, channel, exec, panel or report. No existing runtime caller
is changed by T-0103. No init registration, format default change or feature activation.

`internal/evidenceformat/legacy` is a standalone explicit conversion/export adapter.
It owns neutral legacy JSON DTOs and streaming parsers, and imports evidenceformat,
not capture/evidence/channel. Thus future capture and evidence callers may import
either package without a cycle. Adapters accept record, worker manifest, archive
manifest and session metadata, not just packet lines. They do not walk directories,
open archives automatically, start Fleet, or write JSON evidence. Conversion to a
legacy in-memory DTO must return an error if extensions/presence cannot be represented;
it must never silently discard them. Future runtime wiring is outside this task.

## 2. Primitive encoding, presence and evolution

All fixed framing integers are unsigned little-endian (LE). All offsets are absolute
byte offsets from the file's first magic byte; lengths exclude framing unless stated.
All sums, multiplications, offset conversions to int64/int and cumulative counters
are checked for overflow BEFORE allocation or I/O. Digests are exactly 32 byte strings,
not hexadecimal text. Payloads are byte strings, never base64. Strings are UTF-8,
preserved without Unicode normalization; IDs are values, never trusted filesystem paths.

CBOR uses RFC 8949 core deterministic encoding, definite lengths, shortest integer
encodings, numeric uint32 keys in schema maps, no duplicate keys or trailing items.
Known fields forbid floats and tags. Unknown optional values are retained as validated
raw CBOR, including nested values and exact numeric representation; they are not
decoded through float64. Unknown values must obey the same definite-length, depth,
size, UTF-8, duplicate-key and deterministic-encoding restrictions. A reencoder sorts
outer keys and emits retained values verbatim. It cannot discard extensions on copy.

Each schema map reserves key 0 for `critical`: a sorted unique array of field IDs
whose interpretation is required. An unknown ID listed there yields UnsupportedFeature,
even if its value is optional-looking. Known field type/enum errors are errors, never
zero defaults. Unknown noncritical IDs survive reencoding. IDs 1..1023 are Fleet's
allocation range, 1024..2147483647 future registered extensions, 2147483648..4294967294
private extensions. Key 4294967295 is permanently retired and rejected in every schema
map; 255 is reserved, never assigned. All other unassigned IDs remain unassigned,
not implicit defaults. Assigned/retired IDs and enum codes are never reused. Additional
optional IDs may be introduced in a compatible minor; semantic changes require a
new schema/container major or an unknown required feature. Unknown major/codec fails.

Every field has three distinct states: absent, null (only where permitted), present.
Present zero/empty/false is never omitted by the codec. The Go model uses explicit
presence wrappers and Extensions, not `omitempty` structs. A source Go DTO only knows
the presence it actually contains: pointers distinguish null/value; JSON adapters
preserve the original member presence. They must not claim omitted `seq:0` was present.
Required binary structural fields below cannot be absent; missing legacy evidence
attributes remain absent, rather than fabricated. CBOR null is not a numeric zero.

Timestamp `T` is the fixed CBOR array `[seconds:int64, nanoseconds:uint, offset_seconds:int]`.
Seconds are Unix epoch whole seconds; nanoseconds are 0..999999999; offset is the
original numeric UTC offset, -86399..86399 (new capture uses 0). This represents the
Go zero time (year 1), epoch zero, pre-epoch values and years outside UnixNano's range
without overflow. Go conversion validates year 1..9999 and offset; finer range
requirements fail explicitly. Never call UnixNano on an unchecked time. Ordering
compares seconds then nanoseconds, independent of offset. Conversion to an int64
nanosecond scalar/delta uses checked arithmetic and returns TimeRange on overflow.
No float timestamp or unchecked subtraction. Monotonic clock data and named locations
are not serialized by existing JSON and are not invented. Optional original timestamp
lexemes in legacy metadata retain spelling where needed.

Address `A` is `{1:family,2:bytes,3:original_text?}`. Family 4 requires 4 bytes, 6 requires
16, preserving IPv4-mapped IPv6 as family 6 (never Unmap). Family 0 is an explicit
legacy opaque value: key 2 absent, key 3 required, including empty text. It is not a
valid native capture IP. Endpoint `E` is `{1:address A,2:port? uint16,3:original_text?}`;
absent port differs from port 0. ICMP has no port. Source lexemes preserve differing
IPv6 spellings, endpoint spellings and legacy report equality. A malformed legacy
endpoint is represented as family 0 with exact endpoint text, not silently repaired.
Native records require valid binary endpoints. Path publication may separately reject
unsafe identity values while retaining them in an offline inventory.

## 3. Stable record, context and enum registries

Packet records are CBOR maps. A block-local context table shares repeated attribution
without inter-record deltas or persistent decoder state. Context maps use the same
IDs 1,15,16,17,18 below and preserve each field's presence; their ordinal is zero based.
Record key 19 selects one context, required even for an all-absent legacy context.
Keys 1 and 15..18 on a record override that context; otherwise they inherit its exact
presence/value. This is storage inheritance only: the expanded logical record contains
each original field independently. Index session tables retain segment membership;
durable command/session metadata remains independently available in session documents.

| ID | Logical Record field | Binary value / rules |
| --- | --- | --- |
| 1 | SessionID | text, inherited when absent on record |
| 2 | Timestamp | T |
| 3 | Protocol | enum below |
| 4 | Src | E |
| 5 | Dst | E |
| 6 | Flags | protocol flag map below, including original text |
| 7 | Seq | uint32; absence distinct from 0 |
| 8 | Ack | uint32; absence distinct from 0 |
| 9 | Window | uint16; absence distinct from 0 |
| 10 | PayloadStatus | enum: 1 full, 2 trimmed, 254 legacy text escape |
| 11 | PayloadBytesFull | uint64; original full application payload length |
| 12 | PayloadSHA256 | 32 bytes, hash of FULL original payload |
| 13 | PayloadHead | bytes; absent, null legacy value, empty and nonempty distinct |
| 14 | SrcIPUsed | A; independent of Src, never inferred |
| 15 | ManeuverID | text, context inheritance |
| 16 | RunID | text, context inheritance |
| 17 | ItemID | text, context inheritance |
| 18 | Replica | int64, context inheritance; signed to preserve legacy int |
| 19 | context_ref | uint, structural, < block context count |
| 20 | protocol_text | text, required only with protocol 254 |
| 21 | payload_status_text | text, required only with status 254 |
| 22 | legacy_extra | lossless legacy member map described below |
| 23 | source_schema | uint: legacy record schema if supplied externally; absent if unknown |
| 24 | legacy_lexemes | map of known field ID -> exact source scalar spelling, optional |

For source fields that JSON permits as null, a legacy adapter retains null with its
presence rather than decoding into a zero-valued Go scalar. Native validation and
lossless legacy validation are separate explicit modes. Invalid/unknown semantic
fields cannot support exact derived summaries; they yield unavailable for affected
dimensions and retain original values. Ill-typed, overflowing or invalid full digests
fail conversion, with an individual source error; never manufacture valid evidence.

Protocol codes: 1 TCP, 2 UDP, 3 ICMP (IPv4/IPv6 inferred from preserved family),
254 explicit text escape, 0 unknown/reserved, 255 retired. Codes 4..253 unassigned;
unknown numeric codes fail UnsupportedEnum. The escape preserves a future/legacy
protocol's text but does not pretend the reader can decode/export its packet headers.
Status code 254 similarly preserves a nonstandard source string without declaring
it full or trimmed. Modes: 1 oneshot, 2 pty, 3 replica, 254 text escape, 0 unknown/reserved,
255 retired. Empty legacy mode is escape with empty text, not oneshot.

Flags map: 1 kind (1 TCP,2 ICMP,3 empty,254 opaque legacy text), 2 TCP mask uint16,
3 ICMP type uint8, 4 ICMP code uint8, 5 original text. Mask bits 0..8 mean FIN,SYN,
RST,PSH,ACK,URG,ECE,CWR,NS in that order. Bits 9..15 reserved; nonzero unknown bits
are unsupported until registered. ICMP type/code are separate, not a TCP mask. Native
TCP permits mask 0, UDP uses kind 3, ICMP requires type/code. Exact original Flags
strings are retained when not equal to canonical rendering, including ordering;
opaque text is retained without interpreting it as no flags. All kind enum codes
other than those listed are unassigned, 255 retired. Contradictory typed/text values
fail validation rather than selecting whichever is convenient.

Full payload requires stored length == PayloadBytesFull and SHA256(stored bytes) ==
PayloadSHA256. Absent/null stored bytes may stand for the logical empty full payload
only when original length is 0 and digest is SHA256(empty), while presence is retained.
Trimmed requires stored length <= original length and preserves the exact captured
prefix; native trim requires strictly smaller length and <=4096 bytes. Do NOT hash
that prefix and replace the full hash. Verification reports full hash unavailable for
trimmed payloads; prefix/container verification cannot prove original full bytes.
The codec does not trim, sample or invent raw IP lengths/headers not present in Record.
Legacy prefixes above native policy may be retained within hard record limits, with
source policy marked legacy; oversize input fails, never truncates.

Lossless legacy extras (record 22 and common metadata key 254) use text member name ->
typed JSON value. Value is `[kind,value]`: 0 null (second item null), 1 boolean,
2 number (exact JSON numeric lexeme as text), 3 string, 4 array of such values,
5 object map of text -> such values. Duplicate JSON names are rejected as ambiguous.
Numeric lexemes are syntax validated and never float64 parsed; large integers and
decimal exponents survive. This is binary CBOR evidence, not embedded NDJSON or a
persisted JSON mirror. Known scalar spelling overrides are validated against the
typed value; lexical fidelity is never used to hide contradictory values.

## 4. FEV container framing and integrity

```text
0                 96                         index_start             N-192       N
| fixed header 96 | packet frames ...         | metadata frames ...   | footer192 |
                  each frame: fixed96 || stored_body
packet body after Zstd: u32 context_length || context_CBOR_array ||
                       (u32 record_length || record_CBOR_map) * record_count
metadata body: a bounded deterministic CBOR page (never compressed)
```

Header (96 bytes):

| Offset | Bytes | Value |
| --- | --- | --- |
| 0 | 8 | magic `46 45 56 0d 0a 1a 0a 00` |
| 8 | 2 | container major 1 |
| 10 | 2 | container minor 0 |
| 12 | 4 | header length 96 |
| 16 | 2 | record schema major 1 |
| 18 | 2 | record schema minor 0 |
| 20 | 2 | record encoding 1 = CBOR |
| 22 | 2 | packet codec 1 = Zstd |
| 24 | 8 | required feature bits, v1.0 zero; unknown bits fail |
| 32 | 32 | logical object ID |
| 64 | 32 | SHA256(exact header bytes [0,64)) |

No in-place header update is needed. A newer minor is readable only with supported
required features and valid known fixed fields. Encoding/codec 0 is reserved,
65535 retired, other unassigned codes fail. There is no dictionary codec in v1.

Frame header (96 bytes), used for packet and metadata pages:

| Offset | Bytes | Value |
| --- | --- | --- |
| 0 | 4 | magic `46 42 4c 4b` (FBLK) |
| 4 | 2 | type: 1 packet, 2 metadata page |
| 6 | 2 | flags, zero in v1.0 |
| 8 | 8 | frame ordinal, consecutive from zero over whole file |
| 16 | 8 | first record ordinal for packet; zero for metadata |
| 24 | 4 | count of packet records or page entries |
| 28 | 4 | reserved zero |
| 32 | 8 | stored body length C |
| 40 | 8 | decoded body length U; C==U for metadata |
| 48 | 32 | SHA256(exact stored body bytes) |
| 80 | 16 | first 16 bytes SHA256(exact frame header [0,80)) |

Packet frame contains exactly one independent RFC 8878 frame, dictionary ID flag 0,
known frame content size == U, checksum enabled, window <=4 MiB. No skippable frames,
concatenated frames, trailing padding or shared dictionary/history across frames.
Validate the RFC header and walk its bounded block framing before invoking decoder;
require exact end at C and content checksum bytes. Decoder output must be exactly U;
stop on U+1 output, reject short output and checksum errors. This preflight is a
framing/window guard, not a replacement entropy decoder or security patch.
Compression defaults to Zstd level 1, one compressor; output depends on the pinned
encoder version/options. Future compatible encoders may produce different physical
bytes, but must decode to identical records. Golden physical hashes fix one version.

All packet frames precede the contiguous metadata region. Packet first-record
ordinals are consecutive from 0, independent of timestamps. Record order is file
order; clock regression never reorders records or session roots. Empty segments
are structurally permitted (zero packet frames) for codec tests; durable empty
sessions need only a session document, not a fabricated packet.

Footer (192 bytes), immutable and at exact EOF:

| Offset | Bytes | Value |
| --- | --- | --- |
| 0 | 8 | magic `46 45 56 45 4e 44 00 01` |
| 8 | 2 | major 1 |
| 10 | 2 | minor 0 |
| 12 | 4 | footer length 192 |
| 16 | 8 | complete file length N |
| 24 | 8 | index_start (first metadata frame or 96 if no packet frames) |
| 32 | 8 | index_length (all metadata frame headers+bodies) |
| 40 | 8 | total packet frame count |
| 48 | 8 | total record count |
| 56 | 8 | metadata page count |
| 64 | 32 | SHA256(exact header96 || all packet frame headers+bodies) |
| 96 | 32 | SHA256(exact metadata region including frame headers) |
| 128 | 32 | root metadata page digest: SHA256(its exact body) |
| 160 | 32 | SHA256(exact footer bytes [0,160)) |

Require index_start>=96; checked index_start+index_length == N-192; frame ranges
contiguous and nonoverlapping; no holes/hidden trailing data; page/record/frame
counts agree. Exactly one root page is last. Physical object SHA256 covers EVERY
persisted file byte including footer and is stored externally in manifest/receipt.
There is deliberately no self-referential full-file digest inside the footer.
Prefix hash is verifiable by opaque streaming, not packet decompression. Metadata-only
verification checks header/footer/page/index hashes and cannot claim prefix/full-file
verification unless a separate opaque-hash operation was requested. Hashes provide
integrity relative to trusted expected digests, not authenticity or a signature.

## 5. Hard limits and resource behavior

These are v1 interoperability maxima; callers can impose smaller budgets and receive
LimitExceeded (distinct from corrupt input). A format with larger maxima requires a
new registered required feature/version, not a silent allocation increase.

| Resource | Limit |
| --- | --- |
| file bytes / offset | <=1 TiB and <=MaxInt64 |
| packet decoded body U | <=4 MiB; default target 1 MiB |
| packet stored body C | <=5 MiB |
| one record CBOR | <=1 MiB, nonzero |
| contexts per packet frame / encoded table | <=256 / <=64 KiB |
| records per packet frame | <=16384 |
| metadata body / one metadata row | <=1 MiB / <=256 KiB |
| CBOR nesting | <=16 |
| entries in any CBOR array/map | <=16384 / <=256 |
| one string / byte string | <=1 MiB; still bounded by enclosing record/page |
| Zstd frame window | <=4 MiB |
| metadata region | <=256 MiB per segment |
| construction sort memory / merge fan-in | 8 MiB / 16 streams |
| temporary index disk per writer | default 512 MiB, explicit finite configured budget |

CBOR input-length and structural preflight runs before typed allocations; configure
fxamacker depth/elements/map pairs/duplicate rejection/UTF-8/indefinite restrictions.
Map size is not permission to allocate based on hostile advertised counts. Check
record-length sums, context lengths, and U before decode; no array of all segment
records or metadata pages. Decoder has no unbounded DecodeAll API. A context/page
cache is bounded (default 2 MiB). Counters are uint64; arithmetic overflow is an error.
Cancellation/work budgets are checked between records, frames, pages and merge runs.
Finite byte and frame/block counts bound work on hostile empty-block streams as well
as output bombs; caller may set a total read/work budget, never silently skip work.

Writer admission computes a conservative encoded-size and one-summary-row-per-record
upper bound BEFORE accepting a record. If the next block would exceed contexts,
record count or decoded target, flush first. If segment metadata/scratch/file budget
would be exceeded, return RollRequired BEFORE accepting the record; caller can finish
this segment and retry in a new one. Record-too-large is a separate error. No silent
flow eviction, approximation, truncation or hidden drops. Offline conversion may not
split an original mixed segment just to evade limits: oversized sources fail explicitly
and remain unresolved for operator review. Segment target byte roll is measured on
stored bytes; any accepted batch overshoot is bounded by one 96+5 MiB frame plus
reserved metadata/footer space. Runtime rolling/age/recovery remains T-0105.

## 6. Paged segment index and exact summary semantics

Metadata pages are frame type 2, uncompressed. Each body is a map:
1 page-kind, 2 schema-major=1, 3 schema-minor=0, 4 page ordinal (zero based within
metadata region), 5 array of rows, 6 next page ordinal or null. Common 0/254 rules
apply. Each stream has consecutive linked pages of one kind and a null terminator.
Page references use absolute offset, complete frame length and body digest; the root
contains one reference per stream, not one reference per page. Readers follow pages
sequentially with checked range/ordinal progression and finite counts, avoiding an
unbounded page directory or cyclic links. Page 6's next ordinal, when nonnull, must
equal current+1; the next physical frame starts at current offset+96+C.

Kinds: 1 packet directory, 2 session membership/counts, 3 flow aggregates,
4 time-bin aggregates, 5 provenance, 6 root (exactly one row). 0/255 reserved/retired;
unknown kind fails unless a future optional stream is explicitly announced at root.
Root must identify every byte of the index; unreferenced streams are errors.

Root row IDs: 1 logical object ID, 2 machine text or absent, 3 record count,
4 stored-payload-byte total, 5 full-payload-byte total, 6 first-record T or null,
7 last-record T or null, 8 minimum T or null, 9 maximum T or null,
10 drops uint or null, 11 completeness enum, 12 capture policy,
13 stream descriptors, 14 summary schema [major,minor],
15 exact-membership bool, 16 exact-flows bool, 17 time-bin width seconds (1),
18 total physical packet bytes, 19 source logical schema, 20 missing-time count.
Stream descriptor map: 1 kind, 2 first page offset, 3 page count, 4 total row count,
5 total complete-frame bytes, 6 SHA256(exact complete stream bytes). There are at
most five nonroot streams in v1; empty streams are absent with row count known 0.

Packet directory row IDs: 1 packet frame ordinal, 2 offset, 3 complete frame length,
4 first record ordinal, 5 record count, 6 U, 7 C, 8 stored-body digest,
9 first T/null, 10 last T/null, 11 minimum T/null, 12 maximum T/null.
Directory ranges cover [96,index_start) exactly. ReaderAt metadata reads this row,
NOT the packet frame it describes. Packet readers cross-check it during explicit
decoding. Missing timestamps are counted separately; bounds never include invented
epoch zero. A known Go zero timestamp is an actual year-1 timestamp.

Session row IDs: 1 SessionID text or null for absent identity, 2 presence enum
(1 absent,2 null,3 present), 3 records, 4 stored payload bytes, 5 full payload bytes,
6 first T/null, 7 last T/null, 8 min T/null, 9 max T/null, 10 drops uint/null,
11 completeness, 12 policy, 13 first record ordinal, 14 missing-time count.
An explicitly present empty session string is its own bucket, not absent identity.
Membership is distinct nonempty and empty/unknown buckets in first-seen record order;
session documents can separately describe zero-record sessions not in packet membership.
Counts include every accepted record exactly once. Unknown full-length fields make
that aggregate unavailable (null), never the sum of only known values presented as total.

Flow row IDs: 1 SessionID presence/value bucket, 2 Protocol enum/text tuple,
3 Src E, 4 Dst E, 5 records, 6 stored bytes, 7 full bytes/null, 8 min T/null,
9 max T/null. Rows are sorted by canonical key bytes and coalesced with checked
sums. A flow's semantic key is `(machine, protocol, src endpoint, dst endpoint)`;
directional, includes ports and family, excludes session, TCP flags and ICMP type/code.
This matches current `internal/report/report.go:482` identity. Session is a grouping
dimension, NOT part of cross-session union identity. The legacy equality projection
uses preserved Protocol/Src/Dst source strings exactly; native equality uses the
same canonical strings that BuildRecord renders. Original spellings are necessary
to avoid accidentally merging two historically distinct report keys.

Exact report command counts select all records for the selected machine/session,
across selected segments, regardless of report window (current gatherEvidence behavior).
Command flow count is distinct flow keys in that command; worker and overall flow
counts are UNION cardinalities across commands/segments, never sums of per-segment
or per-session distinct counts. Same tuple on different machines is two flows;
same tuple in two sessions on one machine is one worker/overall flow. Repeated
packets with identical hashes remain separate records; no packet-level deduplication.
No-command report mode can select overlapping segment references without claiming
packet statistics it has not requested. Report manifest digests remain separate
from session roots: existing sorted `file + " " + hex(hash)` joined by newline,
then machine digest aggregation, must not be reinterpreted as a session root.

Time-bin row IDs: 1 session bucket, 2 bin start Unix whole seconds int64,
3 records, 4 stored bytes, 5 full bytes/null. Bins are fixed UTC one-second
half-open intervals [s,s+1), sorted by session and seconds. No flow-per-bin index
in v1. Record timestamps exactly on a second boundary belong to that second,
including negative timestamps (floor, not truncation toward zero). Regressing
clocks still count in their actual bins. Missing/null timestamp records are in
session/root missing-time counts and make bounded time-query totals incomplete.

Supported metadata queries: complete segment/session counts, complete selected
session flow unions, and counts/bytes for unions of whole one-second bins. For a
half-open arbitrary window, exact result is available if boundaries align OR
segment/session min/max prove whole inclusion/exclusion. Otherwise return
UnavailableGranularity; never prorate a boundary bin, return zero, or decode packets.
Current Monitor overlays have arbitrary interval boundaries and an inclusive final
`now` (`internal/panel/monitor.go:487`); those bins can be unavailable with this
index. Inclusive terminal bounds cannot silently be treated as half-open bounds;
only answer if exact inclusion is proved. Finer time-filtered flow queries are
unavailable. T-0106 must surface availability in command totals and overlays.

Completeness enum: 1 complete relative to declared capture policy, 2 partial,
3 unknown; 0 reserved,255 retired. Complete is not a promise of zero capture loss.
Drops are known uint (including zero), or null unknown. Segment-level known drops
are counted once; never copied to every member of a mixed segment. Per-session
drops remain null unless source/writer supplies exact attribution. Session-only
drops remain durable even without segments. A coverage gap or known drops must
be shown separately from exact archived-record counts. Policy map IDs: 1 mode
(1 native full/trim,2 legacy,3 future explicit filter), 2 trim threshold uint/null,
3 max head uint/null, 4 filter description text/absent, 5 sampling description
text/absent, 6 source policy known bool. Merely storing a filter field does not
enable filtering. Missing policy is unknown, not lossless-by-assumption.

Construction: while accepting records, spool bounded CBOR summary tuples and packet
directory rows into binary temporary runs. External merge sort with 8 MiB memory
and fan-in 16 produces session/flow/bin streams and first-seen ordering; multi-pass
merge never opens all runs simultaneously. One tuple per input record is a finite
worst case and is reserved before acceptance. No map of every unique flow/session,
or array of all bins/segments. Keep counters, one packet buffer and bounded merge
heads; scratch and final metadata bytes count in budgets and benchmarks. Across
segments, streaming/external merge computes exact unions with the same finite
budgets; inability to finish is an error/unavailable, not an approximate answer.
Index rebuilding from packets is an EXPLICIT offline/recovery operation, not ingest,
normal browsing, reports, backup, restore or integrity checking.

## 7. Binary manifest and session documents

`manifest.cbor` and `session-<lowerhex(SHA256(UTF8(session_id)))>.cbor` use the following
binary envelope. Safe filename hashing is identical to legacy; only suffix changes.
The document schema is a sequence of bounded pages, NOT one unbounded CBOR array.

```text
fixed header64 || (u32 LE page_length || deterministic CBOR page)* || footer64
```

Header64: magic8 `46 4d 45 54 41 00 0d 0a`; at 8 u16 major=1; 10 u16 minor=0;
12 u16 kind (1 worker manifest,2 archive manifest,3 session); 14 u16 encoding=1;
16 u64 required flags=0; 24 u64 reserved=0; 32 SHA256(header[0,32)).
Footer64: magic8 `46 4d 45 4e 44 00 00 01`; at 8 u64 total bytes;
16 u64 page count; 24 u64 reserved=0; 32 SHA256(all exact bytes before footer).
Outer file digest is SHA256(entire envelope) in acknowledgment/receipt, never itself.
Page length 1..1 MiB, row <=256 KiB; all CBOR limits apply. Maximum document bytes
1 TiB, with caller finite I/O budget. Incremental metadata arrays may grow on disk,
but no API materializes them without an explicit caller limit. Finishing an update
streams the previous version and new pages to a replacement; filesystem atomicity
and publication are the later runtime caller's responsibility.

Page map: 1 page kind, 2 ordinal (consecutive from zero), 3 rows array.
Kind 1 is identity (exactly one row in first page); 2 segment entries;
3 ordered digest references; 4 provenance; 5 session-document references.
Only manifest kinds permit page2/page5, session kind permits page3, all permit
page4. Identity/footer version and kind mismatch fail. Common extensions survive
on envelope semantic header, every page and every row; fixed reserved bytes stay zero.

Manifest identity row IDs: 1 metadata schema [1,0], 2 original SchemaVersion uint,
3 Machine text, 4 generation uint64, 5 logical machine namespace ID bytes32,
6 manifest kind enum (1 worker,2 archive), 7 completeness, 254 legacy extras.
Machine spelling is retained and validated independently before active publication.
No mutex/directory/runtime-only fields are serialized.

Segment entry row registry (all current capture.SegmentEntry fields retained):

| ID | Field | Binary value |
| --- | --- | --- |
| 1 | SessionID | text; legacy empty is present empty, not proved membership |
| 2 | File | text, safe basename before active publication |
| 3 | SHA256 | physical digest bytes32 |
| 4 | Bytes | uint64 |
| 5 | Records | uint64 |
| 6 | Dropped | uint64 or null unknown |
| 7 | StartTime | T, ORIGINAL first-record timestamp |
| 8 | EndTime | T, ORIGINAL last-record timestamp |
| 9 | SchemaVersion | uint original/source schema |
| 10 | Compression | 1 none/legacy,2 zstd,254 text escape |
| 11 | compression_text | text only for escape |
| 12 | logical object ID | bytes32 |
| 13 | format | 1 legacy JSON,2 FEV |
| 14 | container schema | [major,minor] for FEV |
| 15 | record schema | [major,minor] for FEV |
| 16 | index hash | bytes32, footer metadata-region hash |
| 17 | min timestamp | T/null |
| 18 | max timestamp | T/null |
| 19 | Archive Session | original archive storage key text |
| 20 | Archive Sessions | exact original array, paginated via continuation rows below |
| 21 | Archive Path | original relative path text |
| 22 | completeness | enum |
| 23 | source provenance ref | bytes32/null |
| 24 | summary ref | logical object ID of containing FEV (not inline all flows) |
| 254 | legacy extras | lossless member map |

Entry row20 stores a bounded initial array (<=256 session values); subsequent
membership continuation rows use keys 1 entry ordinal,2 next zero-based item ordinal,
3 array<=256 values and row discriminator key253=1. Normal entries use 253=0.
Continuations immediately follow their entry, maintain exact source array order,
and cannot masquerade as another segment. A streaming consumer need not collect
them. Definitive rebuilt membership/counts is in FEV index; original source
Sessions may be unknown/incomplete and must not override validated summaries.
Binary format stores no unbounded embedded arrays or required sidecar. Session
document reference rows: 1 session ID,2 safe filename,3 physical digest,4 bytes,
5 generation,6 logical session ID. Generation is for metadata acknowledgment,
not a segment/session root algorithm or signature.

Session identity row registry (every current SessionManifest field):

| ID | Field | Binary value |
| --- | --- | --- |
| 1 | SchemaVersion | uint original/source value |
| 2 | SessionID | text |
| 3 | ManeuverID | text |
| 4 | RunID | text |
| 5 | ItemID | text |
| 6 | Replica | int64 |
| 7 | Command | text |
| 8 | User | text |
| 9 | Host | text |
| 10 | Mode | numeric enum |
| 11 | AgentStartTime | T, including known year-1 zero |
| 12 | AgentEndTime | T, including known year-1 zero |
| 13 | ServerTime | T or explicit null; absent retained |
| 14 | ClockOffsetNS | int64 or explicit null; signed, zero is known |
| 15 | Records | uint64 |
| 16 | Dropped | uint64 or null if genuinely unknown |
| 17 | SegmentSHA256s | list descriptor below, null distinct from empty |
| 18 | SessionRootSHA256 | bytes32, absent/null retained |
| 19 | AgentSignature | text or null; reserved existing string, NOT bytes/signature claim |
| 20 | mode_text | text for escape |
| 21 | metadata schema | [1,0] |
| 22 | root algorithm | uint, defined below |
| 23 | logical session ID | bytes32 |
| 24 | generation | uint64 |
| 25 | completeness | enum |
| 26 | policy | policy map/null |
| 27 | membership coverage | 1 complete,2 partial,3 unknown |
| 28 | root verification | 1 verified,2 mismatch,3 unavailable,4 partial |
| 29 | physical bytes available | bool, independent of retained metadata |
| 30 | original timestamp lexemes | map of timestamp field ID -> text |
| 254 | legacy extras | lossless member map |

Session field17 is `{1:count uint64,2:first page ordinal uint64}` or null; count0
uses null first-page, and represents an explicit empty list. Omitted17 is unknown.
Page3 rows: 1 ordinal uint64,2 digest bytes32,3 logical segment ID/absent.
They retain the exact source SegmentSHA256s sequence, including repeats. Identity
must be present even for zero records/no raw files/no segment pages. Retaining
metadata does not require opening any packet file. Command/user/host/mode/offset
are never synthesized from packets. Missing identity fields remain absent.

Legacy source integer/digest errors fail explicitly; an empty source root string
is retained as original lexical metadata with verification unavailable rather than
turned into SHA256(empty). Actual empty-session root is the real 32-byte digest.
Legacy schema1/2 manifest loading preserves original schema number, null/absent
segments and session arrays, original order and unknown fields. Semantic empty
arrays use a count0 descriptor; null and absent list markers are explicit fields,
not inferred from having no pages. Manifest identity key8 is the segments list
descriptor (same shape as session17); key9 is the session-reference list descriptor.

## 8. Physical identity, logical identity and provenance

Digest algorithm ID1 = SHA256. Session-root algorithm ID1 = legacy hex concatenation:
`SHA256(lowerhex(digest[0]) || ... || lowerhex(digest[n-1]))`, exactly 64 ASCII
bytes per digest, no separator. Empty known list hashes empty bytes. Binary storage
of component hashes does not change this algorithm. ID0 unknown, ID2 reserved for
a future domain-separated root, 255 retired; no alternative algorithm silently used.
Native FEV session roots use ID1 over new physical digests in capture finalization
order. The file's own physical hash cannot be stored inside itself.

Conversion uses the ORIGINAL session record's ordered digest list as authoritative.
Replace each old digest by its verified converted physical digest IN THAT ORDER.
No timestamp/name/archive-sort reconstruction, including regressing clocks. Missing
or ambiguous mapping/order yields unavailable/partial root verification, never success.
Preserve original algorithm/list/root alongside mapped list/new root. A root mismatch
is recorded as mismatch and prevents a complete verified conversion. Repeated source
digests retain their repeated ordinal positions; counts never deduplicate packets.

Logical IDs are independent of recompression and paths. Algorithm1 inputs are exact
UTF-8 and little-endian length prefixes, with domain byte strings including terminal
NUL. Define `L(s)=u64LE(len(UTF8(s)))||UTF8(s)`.
Machine namespace = SHA256(`fleet.machine.v1\0` || L(machine)).
Session ID = SHA256(`fleet.session.v1\0` || namespace32 || L(session_id)).
Native segment ID = SHA256(`fleet.segment.v1\0` || namespace32 || random32), where
random32 comes from crypto/rand before writing and is retained permanently.
Legacy segment ID = SHA256(`fleet.legacy-segment.v1\0` || namespace32 || source_digest32).
Thus a converted replica and original share the same logical segment ID; physical
hashes are different. Byte-identical files in explicitly distinct acquisition namespaces
need distinct operator-provided machine namespaces, not a filename guess. Unknown
machine identity prevents active publication until an explicit mapping; offline
inventory can retain an unassigned logical ID state. IDs are not proof of authenticity.

Provenance row registry, shared by FEV stream5 and document page4:
1 source format enum (1 legacy JSON,2 FEV), 2 source path text, 3 source bytes uint64,
4 source physical digest32, 5 destination digest32 or absent inside destination itself,
6 logical object ID32, 7 source schema uint/[major,minor], 8 conversion format [1,0],
9 source root algorithm uint/absent, 10 source root32/absent, 11 verification enum,
12 source digest ordinal uint/absent, 13 old digest32/absent, 14 mapped digest32/absent,
15 selection namespace text/absent, 16 unresolved reason text/absent,
17 source digest-list count/absent, 18 row kind (1 object,2 root,3 ordered mapping).
All variable lists are rows, not embedded ever-growing arrays. Inside FEV, destination
digest must be absent to avoid self-reference. External receipts/session documents
can carry complete old-to-new physical mappings. Source expected digest and actual
verification status are never conflated. No conversion time/randomness is added
implicitly to deterministic reencoding. Full converter journaling/activation is T-0107.

## 9. Proposed streaming API contract

Names below fix responsibilities; exact Go signatures can be refined during coding
without changing wire bytes. Every iterator takes context and explicit finite Limits.

* `NewWriter(io.Writer, Header, WriterOptions, ScratchFactory)`; `Append(Record)`;
  `FlushBlock()`; `Finalize(Metadata) (Finalized, error)`; `Abort()`.
  Append success means accepted into this writer; errors report whether input was
  accepted (RollRequired always false). Any partial underlying write poisons the
  writer; it cannot finalize and advertise complete. Finalized contains size, physical
  digest, prefix/index hashes and counters. Caller owns fsync/rename/publication.
* `NewPacketReader(io.Reader, Limits)`; `Next() (Record,error)`; `Finish()`.
  Streaming reader buffers one bounded frame, expands its contexts, then yields
  records in order. It retains raw extensions. EOF of records is not a claim of
  valid finalized container until Finish validates metadata/footer/counts/digests.
* `OpenMetadata(io.ReaderAt, size int64, Limits)` returns `MetadataReader`.
  It reads ONLY header96, footer192 and the index range. Its internal range wrapper
  rejects any ReadAt outside these ranges, and it has no decoder dependency/call.
  Root is located by scanning bounded pages, not by reading packet headers. It may
  stream the index to validate its hash, with no global array. Iterators expose
  sessions, packet directory, flows, bins and provenance one row/page at a time.
* `MetadataReader.Query(...)` returns Value plus explicit availability/coverage;
  `UnionFlows(..., ScratchFactory)` performs exact bounded merges. Neither falls
  back to PacketReader. Page iteration and query results have caller row/work limits.
* `VerifyOpaque(io.Reader, expectedSize, expectedSHA)` hashes physical bytes only,
  as a separately requested operation. It is not called by OpenMetadata. No packet
  decoding is needed for placement, integrity, backup or transfer.
* `ReadManifest`/`WriteManifest` and `ReadSession`/`WriteSession` stream identity,
  entries/digests/provenance pages. No default ReadAll returning an unbounded slice.
  Atomic filesystem document replacement is supplied by future callers, not hidden
  inside the codec. Source document extensions survive all reencoding.
* Legacy adapters provide `RecordIterator`, `ManifestIterator`, `SessionIterator`,
  `FromLegacyDTO`/`ToLegacyDTO` checked bridges, and exact root-order helpers.
  JSON token parsing uses RawMessage/UseNumber plus duplicate checks and exact
  integer parsing; lines and nested values have explicit limits. Reading legacy
  records is only for explicit export/offline conversion. No init-time imports
  invoke a scan and no adapter path discards unknowns into capture.Record.

Typed errors distinguish Corrupt, Truncated, Unfinalized, UnsupportedVersion,
UnsupportedCodec, UnsupportedFeature, UnsupportedEnum, LimitExceeded, RollRequired,
TimeRange, UnavailableGranularity and MissingProvenance. Recovery is an explicit
separate caller operation: complete independently hashed frames before a torn tail
can be reported with accepted record ordinals; no normal reader treats a partial
file or reconstructed footer as finalized original evidence. Recovery counts known
discarded records and reports unknown loss when a torn header cannot establish it.

## 10. Dependency decision and acceptance work after review

Proposed pins: `github.com/fxamacker/cbor/v2 v2.9.6` (MIT, Go1.20), transitive
`github.com/x448/float16 v0.8.4`; `github.com/klauspost/compress v1.18.4`
(BSD-3-Clause core, Go1.23), ENCODER ONLY. No cgo/system zstd/toolchain bump.
[CBOR go.mod](https://raw.githubusercontent.com/fxamacker/cbor/v2.9.6/go.mod),
[compress go.mod](https://raw.githubusercontent.com/klauspost/compress/v1.18.4/go.mod),
[CBOR license](https://raw.githubusercontent.com/fxamacker/cbor/v2.9.6/LICENSE),
[compress license](https://raw.githubusercontent.com/klauspost/compress/v1.18.4/LICENSE).

Do not invoke klauspost decoder, DecodeAll, NewReader or dictionary training. Official
[GHSA-fpmh-frq8-7rj8](https://github.com/klauspost/compress/security/advisories/GHSA-fpmh-frq8-7rj8)
affects <=1.20.1. Bounds, dictionaries-disabled and panic recovery do not repair it.
The encoder import still compiles upstream decoder files, but application code must
have NO call path to them; static source checks and hostile regression tests enforce
the boundary. The affected module will still be visible to module-level scanners;
do not hide it or claim a clean scan. Track precise reachability and upstream refresh.

Decoder is an explicitly copied, private Go stdlib `internal/zstd` snapshot from
tag `go1.26.8`, upstream BSD-3-Clause license, eight production Go files:
bits.go, block.go, fse.go, huff.go, literals.go, window.go, xxhash.go, zstd.go
plus the upstream LICENSE.
Copy to `internal/evidenceformat/internal/stdzstd`; preserve copyright/license;
add source URL/tag and SHA256 of EACH original file plus LICENSE in a provenance
file BEFORE any local edit. The repository tag, not a workstation path, is authority:
`https://github.com/golang/go/tree/go1.26.8/src/internal/zstd`.
Original source hashes will be recorded when copying AFTER this review, not invented
in this proposal. Changes must be a small reviewed diff: package documentation,
bounded window/framing guard integration if needed, and portable test adaptation.
Keep decoding algorithm upstream; no custom Huffman/FSE rewrite. Production source
imports standard library only; actual Go1.23 compilation and four CGO-off target
builds are required before claiming compatibility. No use of private Go imports or
test-only internal/testenv/internal/race in the copied package.

The outer RFC frame guard MUST reject windows >4 MiB before invoking the copied
decoder, including huge single-segment content sizes; cap actual output to U and
compressed input to C. Dictionaries and skippable/concatenated frames are disabled.
Source update procedure: select maintained Go tag, verify upstream file/license
hashes, review upstream diff/security advisories, copy exact files, reapply documented
small bounds integration, run hostile/advisory regression, fuzz and cross-build on
Go1.23 before refreshing provenance. This extra maintenance burden is accepted in
preference to invoking a known vulnerable decoder or changing the toolchain.

After supervisor format approval only: implement standalone library/adapters and
portable synthetic goldens, then test full/trimmed/empty payloads, all fields,
absent/null/zero, year1/pre-epoch/out-of-UnixNano times, IPv4/IPv6/mapped IPv6/ICMP,
several sessions, unknown optional/critical fields, retired IDs, legacy1/2, huge
JSON integers, clock-regression root order, union flows across segments, exact bins
and unavailable bins. Hostile tests cover length overflow, malformed CBOR, huge
advertised collections, excessive nesting, oversized Zstd window/content sizes,
dictionaries, skippable/multiple/two-block malformed frames including the GHSA
regression, bad checksums, truncation, corrupt footer/index, future major/codec.
ReaderAt tracing must prove zero reads of packet ranges and zero decompressions;
opaque verification is tested separately. Fuzz parsers for no panic/bounded work.
Benchmarks compare same-policy JSON/CBOR/CBOR+Zstd INCLUDING metadata/scratch on
tiny/repetitive/high-entropy/IPv4/IPv6/high-flow-cardinality/concurrent-session cases.
No savings or CPU/RSS figures are claimed before measurements. Use synthetic data,
agent/server groups, vet, deterministic golden hashes and reproducible CGO-off
Linux/Darwin amd64/arm64 builds. Runtime remains disabled throughout T-0103.

## 11. Supervisor review choices

Please review framing/limits/registries as a concrete proposal before code/goldens.
The material choices are one-second metadata bins (arbitrary Monitor bins may be
unavailable), block-local attribution contexts plus segment session pages, bounded
external merge summaries, paginated binary manifest/session envelopes, and the
encoder-only compatible dependency with copied stdlib decoder. There is no proposed
relaxation of full-payload hashing, unknown-field preservation or source root order.
No task state/generated/rules/decisions or unrelated documents were edited.
