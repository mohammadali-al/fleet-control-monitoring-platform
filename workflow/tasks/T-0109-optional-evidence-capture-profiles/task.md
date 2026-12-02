---
id: T-0109
title: optional-evidence-capture-profiles
state: draft
touches: [internal/config/config.go, internal/config/testdata/sample.json, internal/capture/capture.go, internal/capture/capture_live.go, internal/capture/records.go, internal/agent/config_apply.go, deploy/README.md]
tests: [agent, server]
after: [T-0108]
shares: {}
model: {claude: "opus high"}
operator_check: "Opt-in per-agent/session capture profiles visibly declare filters, sampling and payload limits; default captures are unchanged, exclusions are distinguished from drops, and exports retain policy/completeness. No traffic is blocked and no old evidence is rewritten."
---

## Why
Optional filtering/sampling can reduce capture cost beyond lossless binary compression, but it
also changes completeness. Separate this opt-in feature from the core storage migration so that
benchmarks and converted files never silently omit evidence. This task stays draft until the
lossless batch lands and its detailed policy semantics are reviewed.

## What to build
### Backend capture policies only; no frontend

1. Design a validated per-agent policy for protocol/destination/port include/exclude filters,
   explicit deterministic sampling rate and retained payload-prefix limit. Specify filter order,
   sampling unit/seed, IPv4/IPv6/ICMP handling, counters and config-update/session-boundary behavior
   in this task's review before code. Default is current traffic selection, all eligible packets,
   current payload prefix and full-payload hashes. Compression settings remain independent.
2. Apply capture-selection rules before packet copying where the supported nft/NFLOG path can do
   so correctly. Unsupported settings fail rather than pretending to save kernel-copy cost.
   Rules must only select logging, never accept/drop/redirect the application's traffic.
3. Every new session/segment records the exact policy version/settings, sampling/exclusion counts,
   captured counts, runtime/kernel drops and completeness. Exclusions/sampling and packet drops
   are separate. Missing counter precision is explicitly unknown; never claim an unsampled capture.
   Keep full original payload length/hash when retaining a shorter prefix for a selected packet.
4. Already-written/converted evidence is immutable. No automatic payload trimming, filtering,
   sampling or retention cleanup of historical files. Exports carry the capture policy and cannot
   label a sampled capture complete. No silent policy fallback on invalid config or reconnect.
5. Unit/isolated-kernel tests show deterministic selection/counters, default parity, policy changes,
   concurrent sessions, malformed rules, no impact on generated application traffic, and correct
   binary metadata/export labeling. Compare packet copying/CPU at identical workload and show
   exactly how much evidence is intentionally omitted; keep this separate from lossless savings.

## Out of scope
No default enablement, converter changes, retention deletion, S3/cold tier, encryption/signing,
traffic control, evidence redaction or production operation. Per-field hash removal is excluded;
full-payload and segment integrity semantics remain as in the core batch.

## Done means
- Reviewed opt-in policy has precise semantics, bounded cost and honest completeness/counters.
- Default behavior and application traffic are unchanged; selected test cases demonstrate the
  documented reduction and policy metadata survives sync/export.
- Existing files never change; agent/server groups, relevant kernel fixtures, vet and reproducible
  builds pass. This draft is not a dependency for completing the core binary-storage tasks.

## Facts this brief relies on
- Capture currently copies matching outbound cgroup traffic through NFLOG:
  `internal/capture/capture_live.go:20`.
- Existing payload/hash fields and trim default: `internal/capture/records.go:34`,
  `internal/capture/records.go:77`.
- Current pushed capture settings: `internal/config/config.go:312`;
  worker capture reconfiguration: `internal/agent/config_apply.go:107`.

## Notes for the doer
Read AGENTS.md, enforced rules, shared binary design and the merged format/rollout spec. This is
an optional draft, not authorized implementation through creation of the brief. Re-audit touches
after T-0108, including any needed summary/export policy plumbing, before marking ready. Use only
synthetic captures, stop on hook refusal, log + commit inside touches when instructed to run.
