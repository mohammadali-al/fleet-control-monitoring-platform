# T-0104 brief audit

2026-12-02, source snapshot `7277a67`. Paths/dependencies/fact line ranges checked; `wf lint`
passes. Independent read-only audit found segment-only pending state could suppress a completed
session record after its packets had synced, including zero-packet sessions. The brief now requires
independent metadata version/digest acknowledgments/retries and regression tests for both cases.

Touches includes capture metadata types for wire/index linkage. T-0102 is still draft, so this
task cannot start until it and T-0103 merge; re-audit their actual interfaces then. Normal ingest
must not restore the existing packet-scanning attribution path. No sync/backup code changed.
