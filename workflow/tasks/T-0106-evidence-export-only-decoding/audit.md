# T-0106 brief audit

2026-12-02, source snapshot `7277a67`. Paths/dependencies/fact line ranges checked; `wf lint`
passes. Supervisor added panel report session discovery and actual report rendering files to
touches. Independent read-only audit also found Monitor's packet-stat scanner and UI zero coercion;
both consumers/touches and metadata-only tests are now explicit, including narrow UI review.

The audit found legacy unknown-membership segments could be excluded by session-export prefilters.
Explicit exports now must decode/filter those candidates or return an honest incomplete/conversion-
required result. Routine page/report/polling paths remain packet-decode-free. Header/footer reads
and opaque integrity hashing are allowed; spies must target packet decoding, not all file opens.
No UI/backend implementation or sample approval is claimed.
