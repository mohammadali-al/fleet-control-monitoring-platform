# T-0105 contract approval

2026-12-05. Approved the isolated doer's native capture contract with the amendments below.
The doer may update that contract and proceed without a second approval pause. Any incompatible
alternative needs supervisor review before implementation. Defaults remain gated; this is not
permission to activate or deploy binary capture.

- Map typed records directly to the reviewed codec, preserving meaningful zero, empty, absent,
  precision and known offset information. No JSON/base64 adapter path or prefix-for-full-hash
  substitution. Proposed bounded compression level 1..3 and block sizes are accepted; existing
  level-1 golden bytes remain unchanged.
- Persist compatible activation proof in owned binary metadata. Same-root process restart while
  offline may continue after a prior compatible activation. A fresh root or unsupported new format
  needs compatible negotiation; converted-file presence is not proof. Connection nonces are never
  reused. Downgrade retains binary objects and reports incompatibility without legacy fallback.
- The 50MiB default is a final physical bound including index/footer reservation, not permission
  for an additional 256MiB index. Use codec pre-admission and retry the same unadmitted record on
  RollRequired. A documented native-only minimum such as 16MiB is allowed if required by codec
  reservations; smaller legacy settings stay valid in legacy mode. Reject impossible native
  budgets before starting capture and never loop through empty segments.
- Shared admission/NFLOG allocation covers current and retired generations. Close/prune retired
  controllers after their last session drains, including idle refresh/watch resources. The
  proposed conservative governed-memory reservation, default 1GiB/four sessions, shared scratch
  and explicit finite metadata caps are accepted; they are not a guarantee of total process RSS.
- Source cancellation must not cancel the context needed to drain/finalize durable storage.
  Failed or bounded finalization leaves replayable journals and honest loss/completeness. Keep
  unrelated commands/sessions responsive. Recover only owned unfinished tails before offers;
  finalized packet bodies are not normal startup inputs.
- Distinguish desired, active and capability-pending configuration. Invalid/transient updates
  preserve the previously accepted working policy, with retries; pending native mode must not
  silently produce a new legacy fallback. Once binary activation has occurred, source/admission/
  disk failures retain Tier0 metadata with incomplete/unavailable status; a journal failure is
  observable and starts no source. Zero retained packets do not prove complete capture.

Additional approved refinements: an omitted pushed section retains the currently effective
selection (initially local); only explicit reset returns to local settings. Unresolved
`src_ip_used` is explicit null, not an invented IP or legacy family-0 escape. Existing native
validation incorrectly requires this attribution to be nonnull despite legitimate resolver
failure. `internal/evidenceformat/record.go` is approved solely to require field-14 presence
while permitting null; packet endpoints 4/5 and other required values remain strict. This
corrects the prototype before any native runtime activation; existing valid golden bytes
must remain unchanged, and the final record contract must document the nullable attribution.

Early recovery audit: PacketReader expands context values by copying them into each record.
Buffering a full block of expanded Records can amplify a legal 64KiB dictionary across 16,384
records to roughly 1GiB, exceeding the proposed per-writer reservation. `reader.go` scope is
approved narrowly for shared guarded parser factoring: validate bounded raw block contents,
then emit one expanded record at a time. Never emit a prefix of a block whose last record is
invalid. Combined recovery decoder/output-writer scratch must fit one reserved lease, not two
independent per-tool limits. This is a resource-contract correction, not a new format or parser.

No packet filtering, sampling, trimming or retention change is approved. No merge, trial merge,
push, release, real-data conversion or live-host work is approved. Parent will review the final
fault/recovery tests, source scope, full suite and reproducible builds before the next task.

Publication audit: repeated CommitSession calls currently rehash every previous closed object,
creating quadratic packet I/O and violating startup recovery's metadata-only rule. Approved the
narrow store.go transaction factoring and worker-only receipt path described in the amended
brief. Receipts bind machine, full physical ID/digest/bytes, verified index identity and exact
single-session membership/count claims. New objects remain fully verified; ordinary archive/
network validation is unchanged. Local file stamps detect local changes but are not semantic
evidence identity. Copy/restore cache mismatch is an explicit revalidation-required condition,
not invalid evidence; integration of explicit revalidation belongs to later deployment work.
Object/index success followed by receipt failure must retain a retryable pending journal.
Final approval requires no old packet-body reads across repeated rolls and restart replay.
The operator has explicitly requested stopping after T-0105; do not start a successor task.
