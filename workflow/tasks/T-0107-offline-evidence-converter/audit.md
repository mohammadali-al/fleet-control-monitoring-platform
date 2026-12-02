# T-0107 brief audit

2026-12-02, source snapshot `7277a67`. Dependency/fact paths and line ranges checked; `wf lint`
passes. Independent read-only audit identified and the supervisor added:

- Resolve historical manifest references by relative path AND expected digest across backup
  data/history; history versions are not coherent generations or snapshots.
- Preserve original session digest sequence; never derive converted root order from archive
  timestamp sorting. Ambiguous/missing order is unverifiable.
- Define selected evidence-only backup restore sets under the existing RemoteDataDir layout,
  permit regenerated non-evidence backup bookkeeping, and test actual restore with a fake remote.

The additional script/converter is a deliverable of the future task, not created or run here.
Sources remain read-only; active/backup/loose files, missing identity, partial/corrupt content and
resume/collision behavior are explicit. Existing code files have no touches; missing shared APIs
must be reported rather than edited implicitly. No real backup inventory/conversion occurred.
