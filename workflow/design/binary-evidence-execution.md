# Binary evidence implementation sequence

2026-12-04. The operator asked to continue the remaining tasks. The active scope
is the lossless chain: prerequisite T-0102, then T-0104 through T-0108. T-0103 is
already reviewed. Optional filters/sampling T-0109 remains draft and disabled.

The operator explicitly prohibits merges until further approval. Keep separate,
stacked task branches, each based on the reviewed predecessor. T-0102 starts from
`task/T-0103`; T-0104 then inherits both dependencies from T-0102. No merge,
cherry-pick of implementation, rebase, main-code integration, push, tag, release,
live deployment or real-data conversion is part of this sequence. Supervisor
bookkeeping remains separate from implementation. Whole-suite tests and repeated
builds run on the task snapshots; integration/trial-merge approval is deferred.

Before each doer starts, the supervisor re-audits predecessor interfaces/touches
and publishes the exact brief in that worktree. Adjacent tasks run serially where
they edit the same files. Doers must not change workflow rules or their brief,
must stop on hook refusal and commit only their own task scope and append-only
log. Every completed implementation stays available for operator review.

The operator's server-side sizing result is reported evidence, not an agent-run
benchmark: 2,936,027,800 NDJSON bytes became 1,400,701,628 FEV bytes, 52.29% saved,
6,928,404 records, 221 internal parts and 3484.59 seconds. Combining source files
did not create one continuous unsegmented encoding. T-0108 must distinguish input
file grouping, output segment rolling and compression-block/window boundaries,
measure allowed settings on identical synthetic records, and avoid promising
larger-file savings. No production evidence may be inspected for those tests.

New runtime writes remain gated throughout implementation and review. Existing
evidence and backups stay untouched. Packaging and staged rollback checks are
included; actual activation and publication still require operator authorization.
