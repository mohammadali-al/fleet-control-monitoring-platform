# T-0105 implementation review

2026-12-05. Approved implementation commits
`923ef5552045562c1b829337790e7ac966078724` and
`830d245e32f2a07f98961615af29812b676f613d` on `task/T-0105`, stacked on reviewed
T-0104 `82faaa3`. Frozen task HEAD is log-only
`4c4cbaccb0c964378e0300862ffeb738d8007ba0`; its exact footer names both implementation
commits and the worktree is clean. Existing-file changes match the amended touches; new files and
agent/server tests are allowed. Supervisor brief/scope commits are separate from implementation.
No merge, trial merge, push, release, production operation or native activation occurred.
The operator explicitly requested stopping after this task; no successor task is started.

Enabled native capture maps typed records directly to CBOR/Zstd FEV segments, retaining
payload hashes, known zero/empty values, nullable unresolved attribution and exact times.
Binary Tier0 journals precede source activation, including empty/unavailable captures.
Ordered segment references, roots, session generations and honest loss metadata use the
reviewed shared store. Defaults remain legacy; initial native activation requires compatible
negotiation, while a durable machine/format-bound proof permits subsequent offline restart.
There is no automatic JSON fallback or capture-policy/retention change.

Configuration validates compression, block/segment limits, queues, memory and scratch budgets.
Shared generation admission and NFLOG ownership prevent quota resets and group reuse while
older sessions drain. Native file size includes index/footer and has zero physical overshoot.
Recovery validates a bounded complete raw block before streaming expanded records, avoiding
large dictionary-expansion buffers. Operational errors remain retryable and retain sources;
source identity is checked before derived recovery output changes. One owned reconciliation
job keeps durable recovery, construction and retirement I/O away from command/control locks.

The publication follow-up removes repeated closed-body hashing during rolls and restart.
New/pending objects still receive full physical verification. Worker-local durable receipts
bind verified objects, metadata/counts and local file-change stamps; only the explicit local
API uses them. Network/archive CommitSession retains full verification. Missing or changed
receipts explicitly require revalidation and preserve journals/data without automatic scans.
These local stamps are cache validity, not portable evidence identity. Restore integration
must explicitly refresh invalidated caches; that deployment work remains outside this task.

Independent read-only review closed the recovery operational-error and source-binding findings
and found no P1/P2 in the receipt delta. Supervisor additionally inspected recovery preflight,
exact replay, resource accounting, scope, synthetic fixtures and the final follow-up diff.

Validation at frozen code HEAD `830d245`:

- Doer agent/server groups, vet, gofmt/diff checks passed. Targeted races passed for capture
  (38.077s), agent (1.123s), evidenceformat (29.649s) and evidencestore (1.329s).
- Supervisor full `scripts/test.sh` passed with unchanged start/end HEAD: both commands,
  every internal package, web and the T-0102 fixture package. No trial merge was attempted,
  following the operator's explicit prohibition; checks used the isolated stacked task tree.
- Synthetic coverage includes native value mapping, interleaved/empty/source-failure sessions,
  hard size/age rolls, write/fsync/publication failures, disk pause, kernel uncertainty,
  interrupted tail recovery, large contexts/corrupt-last-record rejection, identity mismatch,
  exact pointer/index replay, config retry/offline/reset, shared resources and blocked-I/O
  command/control progress. Permission spies actually ran, proving three rolls and restart
  replay work with all prior packet files unreadable; default network publication still
  attempts full verification. Missing/changed receipts are nonmutating and receipt-write
  failure after object publication replays the pending object successfully.
- Doer and supervisor each built all six outputs twice at unchanged HEAD. Both pairs were
  byte-identical and matched each other. SHA-256 values:

| Output | SHA-256 |
| --- | --- |
| server | d8c756ecae579b59dc6cfa1c89a4e4b653e32b437e6ecd61d4631f315967efa8 |
| native / Linux amd64 agent | aecbfdac99f23f849354533af2f70ee7fc1699454f1caf46246e3e9ae6a53960 |
| Linux arm64 agent | 9a2ffdb414357e298f6fb50ae2a370d4f1bf120817306f334aff8de53a738633 |
| Darwin amd64 agent | 9e432766ab6ae903f970445fed3a6de05a80660f25dff59232d3fbb5ca438280 |
| Darwin arm64 agent | 5d8c1880fe4ab646f2ddf3ae618454b48b9d91a8b645e9f701327c3e0ae24a9b |

Nonfatal read-only module-stat cache warnings and enclosing-main automatic VCS metadata are
the already recorded T-0108 build-provenance integration issue. These builds do not establish
production storage savings, throughput or release readiness. T-0106 metadata browsing/export,
T-0107 conversion and T-0108 deployment/benchmarks remain pending. All evidence, packet sources,
identities and filesystem faults used in verification were synthetic.
