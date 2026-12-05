# T-0104 brief audit

2026-12-02, source snapshot `7277a67`. Paths/dependencies/fact line ranges checked; `wf lint`
passes. Independent read-only audit found segment-only pending state could suppress a completed
session record after its packets had synced, including zero-packet sessions. The brief now requires
independent metadata version/digest acknowledgments/retries and regression tests for both cases.

Touches includes capture metadata types for wire/index linkage. T-0102 is still draft, so this
task cannot start until it and T-0103 merge; re-audit their actual interfaces then. Normal ingest
must not restore the existing packet-scanning attribution path. No sync/backup code changed.

## Reviewed implementation audit — 2026-12-05

The operator later prohibited merges. Execution therefore used the reviewed stack T-0103
`b99f980` -> T-0102 `a72381c` -> T-0104, per the execution note; the earlier merge prerequisite
above is superseded. Current T-0104 code is `45efe2b` plus `5d5504e`.

The old source-line facts describe the removed baseline. At the final snapshot, opaque native
sync is `internal/evidence/binary_sync.go:331`, pagination is at 589, connection reset at 79
and source expiry at 715. Publication is `internal/evidencestore/store.go:270` (objects), 619
(sessions), 727 (source manifest) and 1040 (bounded need snapshot). Legacy commit at
`internal/evidence/archive.go:223` uses source metadata and opaque hashes, without packet scans.
Backup dependency validation is `internal/backup/evidence_metadata.go:43` and captured-set
binding is at 270. All are checked in the committed task snapshot, not main's old runtime code.

Existing edits stay in the approved touches or named test groups; new store/channel/fixture
files are free scope. The supervisor amended migration ownership before closeout: final
one-to-many converted-replica arbitration belongs to T-0107 and the T-0108 integration gate.
No native writer, production operation, trial merge, merge or push was performed.
