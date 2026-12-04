# T-0104 preflight audit

2026-12-04. Read-only audit of current transport and backup before the T-0102
predecessor implementation. Re-audit its final APIs before starting this task.

Add worker.go and fleet.go to touches for their explicit evidence dispatch
switches, preserving worker admission and certificate machine identity. Prefer
keeping the existing Sender/Envelope/Handler interfaces: a typed binary-chunk
member excluded from JSON can travel as a bounded binary WebSocket message,
discriminated by ReadEnvelope. Existing sender wrappers then remain compatible.
Negotiate framing/storage/container/schema/compression independently per connection.

Frame design must bind request/connection, authenticated machine, object kind/ID,
full physical digest, byte offset/length and EOF/error. Bound header and payload
(256 KiB initial chunk candidate), validate arithmetic before allocation, and
reject stale/unsolicited/cross-object ranges. Current partial names use a digest
prefix; binary resume must use full identity. Serialize complete message writes,
bound evidence queues by bytes and keep control dispatch responsive to stalls.

Consume T-0103 document readers through validated EOF before trusting their
digest. Session metadata needs independent offers/ack/retries after the final
segment and with zero packets. Do not lose that T-0104 requirement while reusing
T-0102's explicit-pull schema. Never parse packet blocks during these operations.

Backup/restore file ordering is lexical, not a dependency transaction. Publish
referenced objects durably before metadata/ack; interruption cannot expose
metadata claiming absent bytes. Replace JSON-only manifest discovery with bounded
mixed-format readers. Digest equality in an old backup index alone does not
prove remote bytes still exist: test missing/corrupt remote objects. Preserve
history digests and checksum-before-rename semantics. No extra backup production
touch identified beyond the brief; use fake remotes/isolated fixtures only.
