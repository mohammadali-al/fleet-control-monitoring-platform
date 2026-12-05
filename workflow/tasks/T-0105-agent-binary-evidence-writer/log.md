## 2026-12-05 - T-0105 completion

Implementation commits:

- `923ef5552045562c1b829337790e7ac966078724`: gated native capture, typed
  mapping, durable session attribution/publication, recovery, resource admission,
  storage configuration and synthetic fault/control fixtures.
- `830d245e32f2a07f98961615af29812b676f613d`: local worker verification receipts
  and shared atomic publication, avoiding old packet-body scans on roll/replay.

The supervisor prepared this isolated stacked worktree, ran wf start and wired
hooks. Read the required rules, task/preflight, binary storage/execution design,
T-0103 format review and T-0104 contract/log/review. Wrote the contract before
code and implemented only after approval and mandatory refinements. Supervisor
scope additions for record.go, reader.go and store.go were approved/copied before
those existing files changed. No task brief/state/rules/other-task edits by doer.

### Delivered behavior

- Native capture maps typed Record values directly into codec fields; no packet
  JSON/base64 adapter, spool, uncompressed full staging or decoded cache. TCP zero
  seq/ack/window and transport port zero remain known; UDP/ICMP omit TCP fields,
  ICMP ports are absent, source attribution unknown is present null, and exact
  timestamp precision/known offsets survive. Missing required source field14 and
  all other strict endpoint/required validation remain errors. Payload full SHA
  and full byte count remain independent of the retained prefix. Existing valid
  level-1 portable golden bytes are unchanged.
- Storage remains explicitly gated (legacy default), with validated compression
  level1..3, block/segment/age, queue, concurrency and memory/scratch controls.
  The native final-file limit includes reserved index/footer and has zero size
  overshoot; RollRequired retries the same unadmitted record. Default final size
  is50MiB and age300s; native minimum16MiB, existing legacy1MiB config remains valid.
  Legacy concurrency/queue defaults remain unchanged; five concurrent legacy
  captures pass, and retired legacy buffers count against new native admission.
- One worker-wide allocator prevents NFLOG reuse across generations and tracks
  native governed buffer reservations plus a shared scratch lease. Shrinking a
  policy never reserves fewer bytes than an old writer can use. Reader and writer
  recovery scratch share one byte-counted pool. Retired controllers close/prune
  when their last session drains; controller watchers also stop. This is a
  conservative governed-buffer bound, not a measured total Go runtime RSS claim.
- First activation requires compatible negotiated receiver axes and a durable
  machine/tuple-bound binary proof. Same-root restart works offline after that
  proof; converted FEV files prove nothing. Desired/active/pending states are
  logged. Invalid settings preserve the accepted controller; transient or pending
  identical settings retry. Omitted pushed section retains accepted selection;
  explicit disable/reset/legacy are distinct. Receiver downgrade retains native
  objects and reports incompatibility through inherited sync, with no JSON fallback.
- Command/session Tier0 is journaled/fsynced before opening the source, including
  zero packets/source/admission failures. Journal failure starts no source and is
  observable. Source stop/cancellation is separate from durable writer lifetime.
  Binary segment/index/session publication uses exact durable intents and the
  shared store transaction; failures keep the previous readable state and replay
  journal. Ordered roots preserve roll order despite regressing timestamps.
- Startup recovery precedes offers and only follows owned journals/tails. It
  validates a complete block before emitting any record, then streams expansion
  through the shared parser; a63KiB context with16384tiny records does not retain
  a1GiB expanded block. Corrupt-last-record emits none from that block. Private
  patched stdlib decoding remains the only decoder. Incomplete buffered/torn loss
  stays unknown; recovered sessions have no invented end time. Operational I/O,
  scratch, budget and cancellation errors propagate and retain retryability.
  Original header/filename/ID are bound before derived mutation. Repeated recovery
  reuses one owned output and honors disk pause, preserving original tail bytes.
- Exact queue overflow, kernel overrun NOTIFICATIONS, disk/write rejects and
  recovery uncertainty are separate. Kernel notifications are not packet counts.
  Session counters retain exact cumulative known values; segment dropped is null
  and field1025 explicitly refers to session scope, without duplicating totals.
- Activation/recovery/factory/retirement I/O is owned by one bounded background
  reconciliation job, with short state locks, generation checking and bounded
  pending responses. Deterministic blocked factory/proof/recovery fixtures finish
  two unrelated synthetic commands and control dispatch, then cancel/clean jobs.
- Worker-native publication fully verifies each new/pending object, then records
  a bounded durable LOCAL verification cache binding full identity, entry/index,
  single-session counts and file stat. Later rolls/startup replay validate refs,
  order/root/counts and presence from that cache/metadata, without opening closed
  packet bodies. Network/archive CommitSession remains fully verifying. Receipts
  are not semantic identity or imported authority. Copy/restore/stat mismatch is
  explicit revalidation-required, preserves journal/data, and performs no automatic
  scan. T-0108 must integrate/document explicit worker cache revalidation on restore.
  Receipt-write failure after object/index publication replays the pending object.

### Doer validation

- Final scripts/test.sh agent and scripts/test.sh server: PASS. Synthetic
  localhost TLS/HTTP and socketpair tests required approved sandbox escalation;
  the earlier sandbox socket/SO_RCVTIMEO denial is not counted as a passing run.
- Final targeted races: capture38.077s, agent1.123s, evidenceformat29.649s and
  evidencestore1.329s, all PASS. The selected cases cover native/recovery/cache
  publication, shared-generation admission and existing store replay/concurrency.
- Vet over capture/config/agent/evidenceformat/evidencestore, gofmt and
  git diff --check: PASS. Compiler Go1.26.8; module/language baseline remains
  Go1.23.0, using compatible APIs and CGO-disabled Linux/Darwin amd64/arm64 builds.
- Actual permission read spies (not skipped) pass three capture rolls and final
  journal/index replay with all closed packet bodies unreadable. The default
  CommitSession still attempts/full-verifies bodies. Receipt missing/changed
  checks leave published metadata and journal unchanged, and an explicitly
  revalidated synthetic fixture then recovers. Receipt directory write failure
  after object/index publish also recovers without stranding the valid object.
- Fault tests cover journal/write/compression/file sync/rename/directory sync,
  object and session publication, exact current-pointer/machine-index replay,
  ENOSPC, disk pause/resume, queue pressure/kernel uncertainty and cancellation.
  Synthetic logical values/counts/order, native no-new-JSON and untouched legacy
  sentinel cases pass. New native writes remain opt-in; no live capture was used.
- Two complete final scripts/build.sh runs at exact clean code HEAD830d245:
  PASS, all six SHA256s identical. The earlier single build at923ef55 is not a
  passing pair. Nonfatal read-only shared module-stat-cache warnings did not
  change exit status or require changing build scripts/provenance handling.

Final build hashes (all six outputs):

```text
d8c756ecae579b59dc6cfa1c89a4e4b653e32b437e6ecd61d4631f315967efa8  bin/fleet-server
aecbfdac99f23f849354533af2f70ee7fc1699454f1caf46246e3e9ae6a53960  bin/fleet-agent
aecbfdac99f23f849354533af2f70ee7fc1699454f1caf46246e3e9ae6a53960  bin/agents/fleet-agent-linux-amd64
9a2ffdb414357e298f6fb50ae2a370d4f1bf120817306f334aff8de53a738633  bin/agents/fleet-agent-linux-arm64
9e432766ab6ae903f970445fed3a6de05a80660f25dff59232d3fbb5ca438280  bin/agents/fleet-agent-darwin-amd64
5d8c1880fe4ab646f2ddf3ae618454b48b9d91a8b645e9f701327c3e0ae24a9b  bin/agents/fleet-agent-darwin-arm64
```

Known final test timings from Go output: agent command0.400s, internal agent26.472s,
capture5.852s, evidence18.967s, evidencestore0.289s; server command0.380s and its
remaining packages reused the passing Go test cache. Whole-group wall times were
not captured and are not claimed. A final cached vet timing was real0.16s
(user0.38s, sys0.20s); no further tests/builds were run after supervisor release.

### Independently reported supervisor evidence

The supervisor reported a complete scripts/test.sh PASS at unchanged code
830d245, with start/end comparison also PASS. It covered all packages, including
command/internal/web and the saved earlier fixture. The supervisor also ran two
independent complete builds at this same unchanged HEAD: all six hashes matched
each other and the doer's pair exactly. These are supervisor-reported checks,
not additional doer runs. Its bounded independent receipt-delta review found no
P1/P2; the earlier recovery reviewer closed the operational-error/header-binding
findings by inspection. The supervisor inspected actual multi-roll/restart read
spies and receipt fault/mismatch fixtures and reported no additional issue.

### Scope and cleanup

No merge/trial merge/cherry-pick/rebase, push, tag/release/deployment, production
activation, live-host/real-data/credential access or T-0106 start occurred. All
sources, filesystem faults, localhost identities and command-progress probes were
synthetic. No build script, workflow rule, AGENTS/generated or other-task files
were changed by the doer. Git commits used authorized escalation only because the
shared worktree index is read-only in the sandbox; normal hooks passed, with no
hook refusal or bypass. Existing legacy evidence remains untouched and feature
activation remains opt-in.

Owned /tmp/T0105-gocache, both build hash files and the draft log were removed.
All doer command sessions finished; test temporary roots/resources/goroutines were
cleaned up. No owned background process or temporary directory remains. Ignored
build outputs and this worktree remain for review; no binary was activated.
Implementation is frozen at830d245; the final completion commit changes only this
append-only log. Stop after T-0105 as explicitly requested.

<!-- wf: commits=923ef5552045562c1b829337790e7ac966078724,830d245e32f2a07f98961615af29812b676f613d left=- tests=agent:pass,server:pass blocked=no -->
