# T-0102 contract approval

2026-12-04. Reviewed the isolated doer's pre-code `contract.md` and approved its
additive optional session offers, bounded local/wire metadata, atomic immutable
Tier-0 storage, authoritative machine binding and ordered-root reconciliation.
Missing/pruned objects remain incomplete rather than verified; metadata survives.
The legacy channel limit remains 4 MiB; oversized offers fail explicitly without
truncation. T-0104 owns the later independent acknowledged metadata/binary path.

Refinements before implementation: JSON command is nullable so unknown differs
from a known empty command; CSV appends a documented command column. Bound/cache
per-export metadata lookup rather than reading a session file for every packet.
PCAPNG includes explicit empty-session metadata and bounds SHB comments. Reuse
T-0100's metadata/root semantics while hashing verified archive paths; its flat
directory helper cannot be used by staging whole packet-file copies. A new
capture helper file may share the existing private root implementation.

Implementation can proceed within touches/new files. Existing-file scope changes
still require supervisor audit. No binary-writer activation, trial merge, merge,
push, real-data access or deployment is approved.

Postman CLI 1.77.0 has no `status` command; `whoami` reports no account/session.
Organization Context Graph/search are therefore unavailable and were not called.
No workspace initialization or remote publication was performed. Local saved
contract/fixture checks plus synthetic Go integration/export tests provide the
reviewable evidence; they do not prove compatibility with unknown external clients.
