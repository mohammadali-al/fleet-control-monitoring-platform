## 2026-12-05 - T-0104 completion

Implementation commits:
- `45efe2b19ff3be074c40c5e827bd40a26108cf4e`: opaque transport, shared store,
  archive and backup/restore implementation plus fixtures and contract.
- `5d5504e73db09c7e682a02c18c94e449a359d465`: bounded replay lookup, shorter
  snapshot locking, fresh concurrent publication checks, exact session-reference
  binding and flat-worker/nested-archive backup/restore coverage.

The supervisor had already run wf start and wired hooks on this isolated stacked
branch. Read the required rules, task/preflight, binary storage/execution design,
T-0103 wire registry and T-0102 contract/log. Wrote the contract before code and
implemented only after approval. Supervisor brief/review updates were separate
bookkeeping commits. Existing production edits stay within touches; other changes
are new helpers, this task's own files and agent/server-group test fixtures.

### Delivered behavior

- FEVC v1 uses a fixed 160-byte header and at most 256 KiB raw payload. The
  existing Sender/Envelope/Handler interface carries a typed binary member
  excluded from JSON. Handshakes negotiate framing, document storage, container,
  record schema, metadata schema and Zstd codec independently; codec support is
  independent of compression level. Frames bind connection/request, kind,
  logical ID, full physical digest, offset, length, EOF and error. Unknown or
  stale ranges fail. Handshake state is removed on success and all failure paths.
- Bounded worker requests and byte-budgeted, nonblocking data mailboxes keep
  filesystem/transfer work off control dispatch. One sync is admitted before
  request registration. Overflow is sticky and causes cleanup/retry. Source
  hashing occurs once per stable open transfer, with size/mtime/inode checks per
  range, one descriptor and a generation-bound expiry serialized by sourceMu.
  Shutdown releases worker work, descriptors and timers. Stalled-send and stale
  expiry tests cover control progress and cleanup.
- New neutral internal/evidencestore APIs validate document EOF/footer before
  trusting digests, hash opaque objects, inspect metadata/indexes, resume by full
  identity, and publish objects before metadata/ack. Physical checks bind packet
  frame headers/body hashes, prefix, index, root and footer without decoding
  packet blocks. Known source entry counts, drops, times, index hash, compression
  and container/record schemas are checked on intake, skip and manifest import.
  Source schema version remains provenance. Root canonicalization permits trusted
  system ancestors while rejecting symlinks/traversal below the configured root.
- Inventory offers page at 1024 objects with a snapshot cursor; entries/session
  refs pack bounded pages instead of consuming one page per object. Zero-packet
  sessions, late finalization, lost acknowledgments and reconnects retry
  independently of segment traffic. Native session field1024 hash-binds
  generation/finalization to the unchanged T-0103 document schema. Unversioned
  sources stay immutable by digest; supplied generation values are retained,
  and absent clocks never imply completion. Legacy acknowledgment state also
  resets per connection.
- Session bytes are immutable under .versions before replacing a current
  pointer. Old manifest references resolve by exact version digest. Replay/Need
  repairs a current-session/index transaction interrupted between publication
  steps. Session roots preserve reference order and repeated occurrences; mixed
  segments reconcile exact per-session counts, including unequal counts, and
  reject wrong-session references. Metadata-only lookup uses one bounded index
  snapshot per offer page, releases the root mutex before physical hashing, and
  still reads a fresh manifest under lock for every publication/replay.
- Exact source manifests remain in .sources, retaining raw optional CBOR/page
  extensions. Binary metadata is not persisted as JSON. Legacy bytes remain
  legacy, with source-declared membership/count presence retained and missing
  facts unknown. Receive no longer calls scanSessions. Existing explicit legacy
  session APIs remain in use. Incompatible peers retain native evidence and get
  an actionable compatibility error; there is no transcode or lossy fallback.
- Backup hashes opaque bytes and validates references against the captured
  upload set, preventing a concurrent new directory from yielding a remote
  dangling manifest. Remote files are physically checked before an index-based
  skip, so missing/corrupt remote objects are repaired. Objects precede session
  documents/manifests/index; historical content/digests remain additive.
  Restore stages only bounded metadata on the destination filesystem (256 MiB
  scratch budget), installs verified objects first, and validates selected
  dependencies before metadata publication. It recognizes flat worker and
  nested archive layouts using the active selected index kind. Private CA test
  files retain owner-only permissions. Fake SSH targets need no CBOR/Zstd tools.
- No capture writer was enabled. Native replay/conflicts are T-0104 behavior;
  verified one-to-many converted-replica coverage and legacy/converted view
  arbitration explicitly belong to T-0107, with the T-0108 integration gate.
  No speculative coverage API or migration-success claim is included here.

### Doer validation

- Final `scripts/test.sh agent` and `scripts/test.sh server`: PASS.
- Final targeted race checks over channel, evidence, evidencestore and backup:
  PASS. Covered binary mTLS/re-pull/reconnect/resume, checksum retry, disk pause,
  stalled send, stale expiry, concurrent admission/publication, fresh snapshot
  locking, old session versions, both backup layouts and reference binding.
  The 1030-session metadata pagination/lost-final-ack race regression passed
  separately in 100.41s. Its original race attempt timed out during repeated
  index parsing on retry; the fix reads one index snapshot per page, rather than
  increasing the lost-ack wait. Two quiet idle sweeps prove delivery settles.
- `go vet` over all affected production/test packages, gofmt and
  `git diff --check`: PASS. Installed compiler was Go 1.26.8; module/language
  baseline stays Go 1.23.0 and added APIs remain Go 1.23 compatible.
- Two complete `scripts/build.sh` runs at final code commit 5d5504e: PASS,
  CGO disabled, server/native agent and all four supported agent targets.
  All six SHA-256s matched. Nonfatal read-only shared module-stat-cache warnings
  did not change the successful exit status or require changing product code.
- Real negotiated synthetic mTLS WebSocket message-byte measurement:
  3454 FEVC bytes = 2814 raw payload bytes + four 160-byte headers; 2249 JSON
  control/legacy bytes. Native chunks used zero base64 messages. These are
  message bytes, not TCP/TLS overhead or a compression benchmark.
- A deliberately undecodable packet block with valid physical framing, index,
  footer and full hashes serves as a failing decoder spy: opaque ingest,
  re-pull, backup and restore preserve it, while explicit PacketReader fails.
  No production global decoder hook was added. Optional raw CBOR session/page
  fields and exact stored metadata bytes survive backup and restore.
- Legacy fixture failures after removing runtime packet attribution were fixed
  by declaring known source membership in synthetic fixtures, including an
  explicitly indexed old mixed archive. Panel/report production behavior is
  deferred to T-0106. A fleet event test now waits for the PublicIP event's
  contents rather than assuming it precedes the independent online event.

### Independently reported supervisor evidence

The supervisor reported a final full `scripts/test.sh` pass at 5d5504e, covering
all command/internal/web packages and the T-0102 fixture. The supervisor's final
affected races passed backup (8.954s) and evidencestore (1.389s); its earlier
race run passed evidence (125.133s) and channel (2.544s), with an intermediate
flat-layout backup failure subsequently fixed and rerun. The independent static
reviewer closed the timer, skip-claim, version-reference and legacy-reset
findings; that reviewer did not execute tests. The supervisor read the final
snapshot/mutex/layout delta and reported no additional findings.

The supervisor also completed its own two-build pair in this task worktree at
exact code HEAD 5d5504e: exit 0 and six matching hashes, identical to the doer's
pair. No successful isolated /tmp-checkout build is claimed.

Final build hashes (server/native agent/four agent targets):

```text
a6741b669c8d780574d290885d35705af6fac3fd59a5b0292643499f8e8dd619  bin/fleet-server
6152ef2726161c75c28dc8531c863f946e1a125653a92e3222c77f9813b57952  bin/fleet-agent
6152ef2726161c75c28dc8531c863f946e1a125653a92e3222c77f9813b57952  bin/agents/fleet-agent-linux-amd64
473437010237f4a2c590de8eb7c3642fb182c59285960c8fb08d10cd90d3c6b8  bin/agents/fleet-agent-linux-arm64
5dafaf98b04710e3e18a991879c405c449410466484afdff38606b7c5e7c552c  bin/agents/fleet-agent-darwin-amd64
6e65211d32abe982bb9204316639241dab31dd4904479e32aeb6c2d2f16f9f51  bin/agents/fleet-agent-darwin-arm64
```

### Scope and cleanup

No merges/trial merges, cherry-pick/rebase, push, tag/release, deployment, runtime
activation, live-host operations or real-data/credential access occurred. No
Postman account/workspace/cloud setup or AGENTS/rules/generated/other-task edits
were made by the doer. All network tests used local synthetic certificates and
fake SSH remotes. Owned /tmp/T0104-gocache and the temporary build hash file were
removed. All doer command sessions finished; test staging roots, workers,
descriptors and timers were cleaned up. Ignored build outputs remain available
for review and were not activated. No owned background process/temp root remains.

<!-- wf: commits=45efe2b19ff3be074c40c5e827bd40a26108cf4e,5d5504e73db09c7e682a02c18c94e449a359d465 left=- tests=agent:pass,server:pass blocked=no -->
