# T-0107 bounded conversion preflight

2026-12-04. The operator's sizing output demonstrates one old 50 MiB segment
can require four FEV parts under default codec budgets, and one 2.8 GiB combined
source required 221 parts. This is reported context, not a local real-data test.

The converter cannot assume one source digest maps to one output digest. It must
roll safely on RollRequired, retry the unaccepted record, and retain an ordered
one-to-many receipt. Stable part IDs include source logical identity, conversion
format/settings and part ordinal; separately converted replicas must agree.
Session-root reconstruction maps every original ordered entry to its ordered
part sequence, preserves repeated entries, then applies the documented root
algorithm. Preserve the original root and mapping as provenance. Do not silently
increase hard limits or suppress metadata to make the input fit one file.

Do not duplicate a source segment's aggregate dropped count across every part.
Keep unknown per-part attribution unknown while retaining known original/session
totals and exact converted record/payload counts. Missing/ambiguous mappings are
unverifiable, not successful. Mixed-session record order remains intact; rolling
for bounded resources must not become splitting by session to manufacture a
preferred path layout.

This supplements the shared converter design before implementation; re-audit
the final predecessor store/export APIs at task start. Fixtures must cover an
actual roll/retry conversion, repeatability across replicas, regressed clocks,
repeated source hashes and source-byte identity before/after.
