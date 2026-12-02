# T-0105 brief audit

2026-12-02, source snapshot `7277a67`. Paths/dependencies/fact line ranges checked; `wf lint`
passes. Shared independent read-only audit and supervisor review covered writer/index metadata,
receiver-first gating, crash recovery, exact payload-hash semantics and durable zero-packet sessions.

The upstream receiver task now handles session metadata separately from segment acknowledgments.
Normal finalized files are not rescanned on startup; explicit unfinalized-tail recovery is a named
exception. Storage settings do not silently add sampling, truncation or retention deletion.
Re-audit format/receiver APIs after dependencies land. No writer code or real evidence changed.
