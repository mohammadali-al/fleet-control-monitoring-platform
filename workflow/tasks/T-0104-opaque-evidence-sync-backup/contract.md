# T-0104 pre-code contract

Proposed 2026-12-04; implementation awaits supervisor approval. Runtime capture
writing stays off. T-0103's reviewed v1 CBOR documents/FEV and T-0102's explicit
legacy SessionManifest APIs remain authoritative; no packet decoder is used by
this task's ingest, reconcile, backup or restore paths.

## Transport and negotiation

Preserve Sender.Send(Envelope), Handler and existing forwarding wrappers. Add
Envelope.Binary *BinaryChunk excluded from JSON. WriteEnvelope emits exactly one
bounded WebSocket binary message for it; ReadEnvelope distinguishes text control
from binary evidence. Complete message writes are serialized by the WebSocket
writer; range serving uses bounded workers and single-chunk requests, not an
unbounded goroutine/stream per request. Control read dispatch never waits on bulk
I/O: bounded evidence mailboxes use nonblocking admission and explicit overflow
failure. Maximum queued evidence is 1 MiB per active connection; maximum active
object range is one. Writes have deadlines; a stalled socket disconnects and
retains resumable bytes rather than blocking control indefinitely.

FEVC v1 frame, little endian, fixed header 160 bytes followed by raw payload:
0 magic[4]="FEVC"; 4 major u16=1; 6 minor u16=0; 8 header length u16=160;
10 kind u16 (1 segment,2 session,3 manifest); 12 flags u32 (bit0 EOF,
bit1 error; other bits rejected); 16 connection token[32]; 48 request token[32];
80 logical ID[32]; 112 full stored-byte SHA256[32]; 144 offset u64;
152 payload length u32; 156 error code u32 (0 success,1 refused,2 changed,
3 invalid range,4 unavailable). Envelope.ID is hex(request token). Payload <=
256 KiB; error frames have zero payload and EOF. Header/payload exact lengths,
unknown major/flags/kinds, offset+length overflow and offset beyond 1 TiB fail
before allocation/write. Machine is bound by authenticated connection and offer
root, never a frame-controlled filesystem component. Tokens must match current
negotiation and an outstanding exact kind/ID/digest/offset/length request.

Independent JSON capability axes: framing FEVC[1], document storage FMETA[1],
container FEV[1], record schema[1], metadata schema[1], compression zstd[1].
Advertise/accept explicit intersections; no product-version guesses. A fresh
random 32-byte negotiation token is scoped to the current connection context;
responses/requests echo it. New connection invalidates capability/ack/request
state and renegotiates. New peers additionally exchange bounded binary inventory
controls (<=3 MiB, <=1024 object refs per offer, IDs <=4096 bytes); exceedance is
explicit, never truncation. Large CBOR documents use the same chunk transport.
Old peers still exchange legacy objects. A binary inventory on an incompatible
peer is retained locally and reports a compatible receiver is required; never
send FEV as NDJSON, base64 its chunks, transcode or delete it.

## Identity, storage and publication

New neutral internal/evidencestore package imports evidenceformat only plus the
standard library; capture/evidence/backup can use it without cycles. Shared APIs
cover safe root opening, paged Inventory, Object descriptor, Open/VerifyOpaque,
Need/logical lookup, full-identity partial path, CommitObject, CommitSession and
atomic manifest update. Callers explicitly pass worker/archive kind and verified
machine. Preserve unknown CBOR fields/pages and source digest order. Metadata
readers must reach validated EOF/Finish before any digest is trusted. Use finite
T-0103 file/work/row/scratch budgets, <=256 MiB document/index per operation and
<=1024 offered object descriptors; fail bounds explicitly.

Physical identity=(machine namespace, kind, logical ID, full SHA256, exact bytes).
FEV header logical ID, root machine namespace and metadata references must agree
with the authenticated configured machine/offer. Hash opaque stored bytes and
bind the native prefix SHA, every frame stored-body hash, metadata-region/root
hashes and footer to those same bytes before publication. This is physical
framing/hash checking, without packet CBOR parsing or decompression. Source
Open verifies exact offered size/digest on the same descriptor used for serving;
changed source bytes fail. Resume uses full identity hashed into a safe partial
basename and stored-byte offset, never digest prefixes or untrusted paths.
Converted copies deduplicate by logical ID plus validated source provenance;
contradictory physical mappings fail explicitly rather than overwrite identity.

Worker: evidence/<machine>/{manifest.cbor,session-<id-hash>.cbor,seg-<id>.fev}.
Archive: archive/<machine>/{manifest.cbor,session-<id-hash>.cbor,
<session-hash>/seg-<id>.fev}. Multiple known memberships use
_mixed-<full-source-digest>; unknown membership uses _unattributed. Derive
membership only from verified binary metadata. Legacy bytes remain unchanged;
receive no longer calls scanSessions. Legacy entries with unproved membership
and counts are explicitly unknown, placed in _unattributed; never invent zero
or infer membership from existing packet bodies. Existing session JSON APIs
remain for legacy objects/explicit pulls. New binary metadata is never persisted
as JSON, including acknowledgment state and partial-transfer state.

Commit ordering: receive into .partial; exact-size/full hash/physical validation;
fsync file; publish immutable object; fsync object directory; validate all referenced
objects; atomically fsync/rename session and machine manifest; fsync directory;
then acknowledgment. Session finalization is independently versioned by logical
session ID+generation+document digest. Same generation/digest is idempotent;
same generation/different digest, regressed generation or changed finalized
metadata is a conflict. Pending dependencies keep metadata staged, unacknowledged.
Zero-reference sessions publish without segments. A late final session document
is offered after the last segment ack even when no segment is pending. Lost acks
cause identical offers/retries; reconnect clears volatile ack knowledge and
reoffers. Manifest update locks preserve concurrent session additions. Crashes
may leave harmless unreferenced objects, never published dangling references.

## Backup and restore

Discover bounded validated binary manifests and legacy manifests, hash opaque
files, and recognize both flat worker and nested archive layouts. Do not rely
on size-only digest reuse. On backup stage/checksum every referenced object
first, then publish session documents, then manifests, then ordinary JSON backup
index. Skip only after remote size/hash verification; index equality does not
prove remote bytes exist. Missing/corrupt remote objects are repaired before
publishing references. If an object fails, dependent metadata/index publication
fails. Existing additive data/history versions and old digest suffixes are
preserved unchanged; no rewrite/prune/transcode. SSH remote needs only storage
commands and sha256sum, never CBOR/zstd programs. Restore follows the same
dependency order, verifies bytes before atomic rename and validates all selected
metadata dependencies before publication; failure leaves the prior metadata
visible. Tests use fake SSH remotes, synthetic mTLS certs/packets and temporary
roots only, including missing/corrupt remote objects, interruption and byte equality.

## Evidence required before freeze

Agent/server groups; targeted channel/sync/store/backup race tests; vet/gofmt;
CGO_ENABLED=0 Go 1.23-compatible reproducible builds for all four agent targets.
Synthetic actual WebSocket tests report raw negotiated binary frame/control bytes
and packet-decoder access spies (zero on ingest/re-pull/restart/backup/restore).
Cover legacy/new matrices, wrong machine/logical ID/stale range, metadata-only
and late finalization, lost ack/reconnect, full digest resume, checksum retry,
queue saturation/control responsiveness, concurrent sessions and disk pause.
No capture writer, export/converter or deployment work is implemented here.

## Supervisor approval refinements (2026-12-04)

Approved for implementation. Source hashing occurs once per stable open transfer,
with one bounded active descriptor; range reads check size/mtime/inode/change
state, and receiver final hashing is authoritative. Never hash a whole object
per chunk. Zstd capability 1 identifies framing/codec, not compression level.
Preserve raw optional CBOR/page extensions; unsupported kinds/critical features
fail without rewriting source evidence. Explicit source-declared legacy counts
or single membership may stay known; absent data stays unknown, without scans.
Opaque reconciliation/backup hashes may be linear. All pending work, descriptors,
metadata and disk-pause queues are bounded; overflow/timeouts clean up requests
and retain objects for retry without blocking unrelated control dispatch.

Native session identity optional registry: key 1024 is a deterministic CBOR map
{1: generation uint64, 2: finalized bool}. It supplements existing schema keys
23 (logical session ID) and 24 (generation); both generations must agree. These
bytes are inside the session document's physical digest. Presence is required
for native versioned updates; final=false may advance to a larger generation,
final=true is immutable except exact replay. Legacy/converted documents without
1024 remain explicitly unversioned, immutable by digest; no completion inference
from missing/zero clocks. The store validates this optional registry itself;
no predecessor codec edits are needed. Regressions/conflicts are checked against
durable session bytes, including after restart and restore.

## Approved migration ownership handoff (supervisor, 2026-12-04)

T-0104 retains native logical-ID conflict/replay behavior, complete physical IDs,
ordered session-reference occurrences, raw provenance fields and exact source
manifest documents under `.sources/`. It does NOT claim converted-replica
coverage or suppress an old agent's original legacy offer after migration.
T-0107 owns the actual stable-part/ordered one-to-many receipt format, complete
verified mapping coverage, Archive.Need/Segments arbitration and legacy/native
representation selection. It must suppress legacy only when ALL mapped parts
are present and verified, preserve repeated source-reference occurrences, and
cover old-agent push/pull after conversion. T-0108 gates that end-to-end migration
behavior. No speculative one-to-one mapping API is added by T-0104.

Implementation bounds refine the original proposal: <=1024 objects per offer
page with explicit snapshot cursor; native sessions and entries pack up to 128
rows per bounded page. Documents have an explicit 16 MiB / 1024-page operation
budget (no truncation). Source generation/finalization is optional field1024 as
above; absent conversion/legacy version semantics remain unversioned. Root
session filenames are current pointers; exact immutable bytes are retained at
`.versions/<canonical-session-name>-<full-document-digest>.cbor` before pointer
replacement. An old index reference resolves its immutable version. A replay
repairs an unfinished session-reference publication before acknowledgment.
Restore stages metadata only, on the destination filesystem, with a 256 MiB
finite scratch budget; verified opaque objects are installed first. A failed
restore may leave harmless unreferenced objects, while prior metadata remains.
