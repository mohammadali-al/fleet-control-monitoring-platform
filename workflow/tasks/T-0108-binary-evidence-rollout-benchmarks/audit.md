# T-0108 brief audit

2026-12-02, source snapshot `7277a67`. Paths/dependencies/fact line ranges checked; `wf lint`
passes. Shared independent read-only audit and supervisor review checked rollout scope against
the existing installer/upgrader/build/release entry points. Archive-preserving upgrade policy
stays intact; conversion is never an implicit startup/install operation.

Acceptance includes converter/script release assets and checksums, receiver-first canary activation,
mixed-version/rollback limits and the full storage footprint in benchmarks. Sampling cannot be used
to claim a lossless compression gain. No measured reduction, release or production change is claimed.
