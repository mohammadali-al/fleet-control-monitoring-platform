## 2026-12-01 — T-0101 implementation

- Changed machine resource sampling/reporting from 15s to a fixed 2s interval.
- Exposed cumulative busy CPU jiffies (USER_HZ) and non-loopback TX bytes from the existing sampler, and carried both counters alongside existing resource payload gauges.
- Added monitor.ResourceSink and VMStore.WriteResource for the five requested worker series, labeled only by agent. Shared the existing import encoding/HTTP tail without changing the probe Sink or monitor.Sample schema.
- Bound resource persistence through Observe using the same VMStore client. Live resource state still updates with no configured resource sink or when a write fails; failures are logged.
- Added tests for the interval, counter payloads across two samples, sampler CPU units, resource-sink dispatch, shared store wiring, nil/failing sinks, exact series/labels/timestamps, and import failures. New VM import tests use an in-memory HTTP transport; no live VM or real evidence data was used.
- Validation passed: ./scripts/build.sh; ./scripts/test.sh agent; ./scripts/test.sh server; git diff --check. A second full build produced identical SHA-256 hashes for the server, agent, and all four cross-compiled agents.
- Caveat: followed What to build's explicit instruction to preserve linkTxBytes filtering. Egress includes all non-loopback interfaces and may include veth/bridge traffic; the brief's final exclusion note conflicts with that instruction. Physical-interface filtering remains a future refinement.
- Documented the design's OSS raw + vmagent 1-minute aggregate retention approach in the resource writer. The agent_upload_bytes_total counter remains future work requiring the pull path.
- No frontend, per-command/session profiling, session/command metric labels, deployment changes, push, tag, or merge.

wf:
  task: T-0101
  build: pass
  tests: {agent: pass, server: pass}
  reproducible_build: pass
  left: []
