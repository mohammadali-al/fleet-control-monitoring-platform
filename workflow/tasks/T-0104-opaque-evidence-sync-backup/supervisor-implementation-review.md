# T-0104 implementation review

2026-12-05. Code reviewed at `45efe2b19ff3be074c40c5e827bd40a26108cf4e` plus
`5d5504e73db09c7e682a02c18c94e449a359d465`. Approved as the opaque receiver/storage
prerequisite for T-0105, within the amended task scope. Frozen task HEAD is log-only
`82faaa3a1064a7fa39cc1dfe7de5f7d2e570b9da`. The append-only log and its footer name both
implementation commits; the final diff changes only that log and the worktree is clean.
No merge, trial merge, push, deployment or new binary capture activation is approved.

The implementation retains Sender/Envelope/Handler behavior and adds independently negotiated
format axes, connection/request-bound FEVC frames, a 160-byte header and raw chunks up to
256 KiB. Per-machine request admission, bounded queues and separate source ownership keep
bulk reads and stalled sends away from command dispatch. Full identity/digest resume and
same-open-file source verification replace repeated whole-file hashing per chunk.

The neutral store validates physical frames/index/footer hashes without decompressing packet
bodies. Session generation/finalization is hash-bound; old immutable versions remain available
by digest. Publication/replay checks require the durable index reference before acknowledgment.
Per-session counts for shared segments, original ordered roots including repeated references,
source-entry claims and machine identity are checked. Raw optional CBOR values and exact source
documents are retained. Inventories beyond 1,024 objects use bounded pages and settle after
acknowledgment; zero/late metadata and lost acknowledgments retry across reconnections.

Backup validates dependencies against the captured/uploaded set, physically rechecks remote
bytes before skipping, and preserves additive history. Restore publishes opaque objects first
and stages bounded metadata on the destination filesystem. Selected-index layout resolution
supports archive and flat worker layouts, while private key modes remain protected. Packet
bytes and binary metadata survive unchanged.

Review fixes covered stale source timers, failed-handshake state cleanup, long-held control
locks, replay claim bypass, immutable-version lookup, interrupted index publication, explicit
legacy count presence, mixed-session attribution, captured-set races and flat restore paths.
The final independent reviewer closed its three P2 findings and legacy reset issue by static
inspection; it did not run tests. Parent review checked the bounded snapshot follow-up and
its lock-release/concurrent-publication regressions. No unresolved finding remains in this scope.

Validation:

- Doer agent/server groups, vet, targeted races, gofmt/diff checks and build pair passed.
- Supervisor full `scripts/test.sh` passed on final 5d5504e, including both commands, all
  internal packages, web and the saved T-0102 fixture. Earlier failures were corrected by
  explicit synthetic legacy attribution and a deterministic asynchronous-event assertion.
- Supervisor race checks passed for evidence (125.133s) and channel (2.544s); final affected
  backup/store races passed at 5d5504e (8.954s and 1.389s). The earlier pagination timeout was
  fixed with one manifest snapshot per offer page, without raising the retry timeout.
- Opaque poison fixtures pass ingest/re-pull/backup/restore while explicit packet reading
  fails. Tests cover 1,030 session commits, quiet idle sweeps/lost acknowledgment retry,
  reconnect/resume, corrupt prefixes, disk pause, source-claim contradictions, timer ownership,
  per-session shared counts and control progress. The wire check reports FEVC bytes, not TLS
  or WebSocket framing overhead; packet payload is raw rather than base64.
- Supervisor built all six outputs twice at exact unchanged HEAD 5d5504e with identical hashes:

| Output | SHA-256 |
| --- | --- |
| server | a6741b669c8d780574d290885d35705af6fac3fd59a5b0292643499f8e8dd619 |
| native / Linux amd64 agent | 6152ef2726161c75c28dc8531c863f946e1a125653a92e3222c77f9813b57952 |
| Linux arm64 agent | 473437010237f4a2c590de8eb7c3642fb182c59285960c8fb08d10cd90d3c6b8 |
| Darwin amd64 agent | 5dafaf98b04710e3e18a991879c405c449410466484afdff38606b7c5e7c552c |
| Darwin arm64 agent | 6e65211d32abe982bb9204316639241dab31dd4904479e32aeb6c2d2f16f9f51 |

The separate temporary `/tmp` checkout build failed Go VCS discovery and was removed; it is
not counted as a passing build. Normal task-worktree builds emitted nonfatal read-only module
stat-cache warnings. T-0108 explicitly owns checkout-independent build provenance and release
packaging; these local build-environment observations are recorded in its preflight.

Required next work remains T-0105 native writing/recovery, T-0106 metadata-only browsing/report
and explicit export, T-0107 conversion and complete verified multipart representation selection,
and T-0108 lifecycle/packaging/benchmarks. Converted-replica arbitration and production release
readiness are not claimed here. All captures, TLS identities, backup remotes and fixtures were
synthetic; production evidence, credentials and backups were not accessed.
