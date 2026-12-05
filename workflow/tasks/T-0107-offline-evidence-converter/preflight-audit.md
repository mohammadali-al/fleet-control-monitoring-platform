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
## Stable codec/store API audit — 2026-12-05

Read-only inspection used main 0fa3f57 for the current brief and T-0104 frozen 82faaa3
(code 5d5504e) for APIs. T-0105 implementation was not inspected. Recheck after T-0106.

- `evidenceformat.LegacySegmentID` is the canonical source group, not every child part.
  The store rejects differing physical hashes under one object ID. Derive stable child IDs
  from source group, conversion version/settings and ordinal. Register a minimal multipart
  provenance extension for group/ordinal/count/settings rather than overloading existing
  one-to-one fields. `MappedRoot` supports only 1:1: flatten ordered child digests through
  `SessionRoot`, preserving every original source-entry occurrence, including repeats.
- Canonical FEV bytes must not depend on absolute source roots, renamed copy filenames,
  filesystem times, conversion wall time or agent/archive enclosing-metadata differences.
  Provenance is hashed into FEV bytes by the writer. Keep intrinsic packet values and
  canonical settings in the object; retain every original path, metadata variant, root and
  verification result in external binary receipts. Actual packet timestamps are unchanged.
- Publish verified coverage atomically only after all mapped parts physically verify. Use
  one representation selector across ordinary inventory/metadata/export. Before complete
  coverage, prefer a complete original and exclude overlapping converted parts from totals;
  preserve physical inventory visibility. Afterwards choose the complete converted set and
  suppress original offers by authoritative machine plus original digest/size, not filename.
  Missing, partial or contradictory mappings do not establish coverage.
- T-0104 `ImportManifest` preserves page-4 mappings in exact `.sources` documents but does
  not merge them into active coverage. Existing `evidencestore/store.go` scope now covers
  that atomic import/publication boundary and associated Need/Needs decisions. Schema scope
  covers validation if multipart fields become registered known fields. Do not silently let
  old readers treat unrecognized critical mapping semantics as ordinary duplicate captures.
- Re-audit all T-0106 consumers before editing. In the reviewed predecessor, legacy session
  loading/reconciliation in `internal/evidence/session.go` bypasses converted-session mapping;
  additional existing-file scope is not pre-approved before the consumer implementation exists.

