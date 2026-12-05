# T-0105 native capture contract

Approved with mandatory refinements 2026-12-05; implementation authorized. T-0103's
format and T-0104's evidencestore/negotiation remain authoritative. Default
capture stays legacy; enabling native writing is an explicit gated setting.

## Native values

- Map capture.Record directly to evidenceformat.Fields/Context: session and
  maneuver/run/item/replica attribution, exact Timestamp (including known offset), numeric protocol,
  binary addresses, integer ports, typed TCP flags or ICMP type/code. Unknown
  attribution source is PRESENT null; missing field14 remains rejected. Approved
  minimal record.go validation permits only that exception; endpoints4/5 and
  all other required fields stay strict, existing valid golden bytes unchanged. No JSON,
  base64 or legacy adapter between the native record and codec.
- TCP seq/ack/window are present even when zero; absent for UDP/ICMP. ICMP
  endpoints have no ports; UDP/TCP port zero remains present. Empty TCP flags
  are a known zero mask; UDP flags are known empty, ICMP 0/0 is known.
- Payload status/full length/full SHA256 are present. Prefix bytes retain the
  current trim policy exactly; an empty native payload is a present empty byte
  string, not null. Never hash the retained prefix in place of the full payload.
- Session metadata persists command/user/host/mode and maneuver/run/item/replica,
  including known empty/zero values. Unknown server clock/offset/signature are
  null; unset agent start/end are null, not an invented epoch/year-1/end time.
  A real start/end is written only when observed. Version/final state uses
  T-0104 key1024 plus keys23/24; ordered roots use format algorithm1.
- Codec computes exact membership/counts/full and stored bytes/time bounds and
  paged flow/bin summaries during Append. Session references preserve roll order
  irrespective of clock regressions. Zero-packet/failing source sessions retain
  Tier0 and their explicit empty reference list/root.

## Settings and process-wide admission

New capture settings (zero selects default except explicit selectors):

| Setting | Default | Accepted nonzero values |
| --- | --- | --- |
| storage_format | empty = legacy | legacy, fev1 (gate) |
| disabled | false | true explicitly disables new sessions |
| reset | false | true selects local config; exclusive with other settings |
| compression_level | 1 | 1..3 |
| block_target_bytes | 1048576 | 65536..4194304 |
| max_active_sessions | 4 | 1..16 |
| packet_queue_packets | 256 native / 4096 legacy | 1..4096 |
| memory_budget_bytes | 1073741824 | 268435456..8589934592 |
| scratch_budget_bytes | 268435456 | 16777216..2147483648 |

Segment bytes/age remain 50MiB/300s (legacy 1MiB..1GiB; native 16MiB..1GiB,
1..86400s); native MaxBytes is the HARD final-file bound including index/footer.
disk guards remain 80/90 (1 <= warn < pause <=100). Existing trim defaults
are unchanged. NFLOG base must leave its 1024-group allocation range in uint16.
All fields participate in IsZero, validation and push mapping. Omitted pushed
section keeps current effective settings (initially local); reset selects local.
Explicit legacy/disabled/reset are distinguishable.
Validate before replacement; failed or capability-pending identical updates retry.

One worker owns admission/NFLOG allocation shared by active and retired controllers.
Admission reserves R=192MiB+4*block_target+65536*queue bytes per native writer
(codec/CBOR/sort/metadata/queue envelope); sum(R) <= memory_budget and session
count <= max_active. This bounds governed buffers, not unrelated Go runtime RSS.
Legacy concurrency/queue defaults remain unchanged; its buffers and NFLOG groups
are accounted during native overlap, and may block new native admission.
Scratch reservation is shared, default 64MiB/writer, and its sum never exceeds
scratch_budget (including recovery). Source datagrams are <=65536 bytes, with
bounded byte-accounted queues; allocation/config updates cannot reset quotas.
Changing a budget below existing reservations admits no more sessions until
drained. NFLOG groups are released only after source close/drain. No modulo reuse.
Retired controllers close/prune on their last drained session; their refresh
watchers stop then. Source cancellation is separate from durable writer context;
orderly stop drains and finalizes before releasing admission.
Tier0 journal <=1MiB/session, <=4096 ordered segment refs/session; exceeding a
finite metadata budget explicitly pauses that session and preserves its journal.
No eviction/truncation. Existing T-0104 16MiB/document limits remain explicit.
Codec pre-admission reserves final index/footer inside FileBytes=MaxBytes;
RollRequired retries the SAME unadmitted record after finalization. Final size
overshoot is ZERO; impossible first-record admission fails explicitly, never loops.

## Activation and transitions

Use authenticated Envelope.Transport.Binary (T-0104's independent negotiated
axes), never connection/product-version guesses. Initial fev1 config remains
pending until compatible capability is observed; no silent legacy capture.
Before activation atomically persist binary owned proof keyed by machine and
supported storage/container/schema/codec tuple. Only this proof permits same-root
offline restart; converted/existing FEV files prove nothing. Afterwards offline
capture continues; reconnect downgrade retains/offers no incompatible
objects and reports incompatibility through existing evidence sync behavior.
Fresh roots/unsupported tuples remain pending until negotiated compatibility.
One bounded owned background job performs proof/recovery/factory/retirement I/O;
short state locks and generation checks keep command/control dispatch independent.
Recovery uses its actual cancelable context; writer drain has a separate lifetime.
Configuration changes affect only new sessions; existing writers keep one policy.
Desired/active/pending states are explicit; valid desired native pending capability
never silently starts legacy sessions. Invalid config preserves the accepted policy.
Transient construction failure
also preserves it, logs status and allows identical retry. Disabled stops new
capture; legacy is an explicit selection, never an automatic fallback. Commands
continue best effort regardless of journal/source/writer failure.

## Durability, publication and recovery

1. Before source activation: atomically persist owned binary Tier0 journal
   (session identity, policy, generation, counters, ordered committed refs,
   active tail ID, publication intent); file sync, rename, directory sync.
   Commit initial nonfinal zero-reference session via shared CommitSession.
   Failure starts no packet source; attribution is not knowingly captured volatile.
2. Active segment: owned .part binary FEV plus bounded binary sort scratch only.
   Journal names the tail BEFORE opening/accepting records. Completed blocks may
   survive; buffered/incomplete packets are not claimed durable. No JSON spool.
3. Roll/stop: finalize index/footer; sync segment; persist exact publication
   intent (Object+entry+next session generation) in journal; shared CommitObject
   installs immutable object then atomically updates machine manifest. Persist
   ordered ref/counters, publish session through CommitSession (immutable version,
   current pointer, machine reference), then clear intent/tail in journal.
   Each failure retains prior readable published state plus owned replay intent.
   Identical retry uses exact bytes/IDs; never assigns a replacement digest to a
   published identity. Shared store mutex preserves concurrent session entries.
4. Stop publishes observed end and final=true only after successful publication;
   zero/failure sessions also publish metadata. On failure retain journal and
   unfinalized state for retry. Delete owned journal only after durable final ack
   from local store (not transport ack); sync directory. No evidence deletion.
5. Before startEvidence/offers, recover owned journals serially with admission.
   Replay exact completed publication intents first. Only named unfinished .part
   tails may invoke new bounded recovery API in evidenceformat, reusing its
   framing/parser/private patched decoder; preserve complete blocks in order and
   rebuild binary summaries. Never decode/scan finalized .fev packet bodies.
   A finalized pending part uses opaque metadata APIs and exact replay instead.
   Recovery retries reuse one journal-owned derived output and honor disk pause.
   Structural tail damage is distinct from retryable I/O/scratch/context errors.
   Uncertain/corrupt tails retain original owned bytes, report incomplete, and
   never advertise a guessed complete result. Recovery may be retried identically.

Source/admission/disk failures retain Tier0 with incomplete/unavailable status;
journal failure is observable and starts no source. Separate exact queue-overflow,
disk-paused/write-rejected records from kernel
overrun NOTIFICATIONS. Notification count is not packet count. Crash-buffered or
unframed tail loss is unknown; do not claim zero. Persist optional binary loss
detail field1025: field8=1 means session counters; field8=2 plus field9=sessionID
is segment scope referral. Segment drops are null, with no repeated session totals.
Session dropped=null when total unknown; completeness partial/unknown.
Recovered interrupted sessions have no fabricated end and retain unknown total
loss even if all surviving blocks validate. Errors log the publication boundary.

## Synthetic proof and closeout

Inject owned filesystem/codec failures at journal, write, compression, file sync,
rename, directory sync, object index and session pointer/reference boundaries;
restart/replay each, including ENOSPC, truncated block/index and lost finalization.
Test interleaved sessions/clock regressions, long running rolls, empty/source
failure, stop drain, queue saturation/kernel unknown, disk pause/resume, identical
config retry, pending/compatible/offline/downgrade, and retired-generation quotas
and group uniqueness. Compare native logical records to synthetic legacy values
with explicit TCP known-zero differences; assert no new JSON/base64 evidence.
Keep level1 golden bytes unchanged; agent/server, targeted races, vet, gofmt/diff,
then code commit/freeze notice and unchanged-HEAD two build pairs. Final append-
only log commit records exact implementation SHAs/results/cleanup. No merges,
push, deployment, activation, real inputs or other-task/rule/build-script edits.

## Approved local publication refinement

Worker-native object publication retains full physical verification for new/pending
objects, then writes a durable bounded local receipt binding the complete object,
validated single-session count, source entry/index identity and filesystem stamp.
Local native session publication reuses the shared atomic transaction and validates
ordered refs/root/counts against receipts/current metadata/stat; it does not reopen
closed packet bodies. Network/archive CommitSession remains fully verifying.
Receipts are a LOCAL cache, never semantic identity or imported verification authority.
Copy/restore/stat mismatch requires explicit revalidation; retain journals/data and
report retryable pending status, without an automatic old-body scan. T-0108 must
include this cache/revalidation limitation in worker restore integration. Pending
object receipt-write failure replays from exact object/intent, without data loss.
