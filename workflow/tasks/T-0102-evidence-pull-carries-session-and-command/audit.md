# T-0102 execution audit

2026-12-04. Operator authorized continuing the remaining lossless evidence work;
their earlier prohibition on merges/pushes remains in force. T-0100 is already
merged. T-0103 is reviewed on `task/T-0103` at `b99f980`; T-0102 starts there so
the subsequent task branches inherit both prerequisites without a merge.

The legacy pull/export behavior described in the brief still holds. Its payload
location was wrong: `ManifestMsg` lives in `internal/evidence/manifest.go:30`, so
that file is added to touches before implementation. Channel envelope constants
and correlated dispatch are separate from that payload. T-0100's exported
session read/write/reconciliation helpers are present; preserve their schema and
authoritative original hash order. Archive timestamp sorting is not hash order.

Contract review before implementation must specify bounded session offers,
missing/partial/mismatched provenance, atomic/idempotent metadata storage and
additive command export fields. Zero-packet sessions must work for explicit pull;
independent idle-offer acknowledgments/retries belong to T-0104. Only generated
fixtures and temporary services/certificates may be used. No real data, deployment,
conversion, merge, trial merge or push is authorized by starting this task.
