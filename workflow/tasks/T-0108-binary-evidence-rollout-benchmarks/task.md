---
id: T-0108
title: binary-evidence-rollout-benchmarks
state: ready
touches: [scripts/build.sh, scripts/build-agents.sh, .github/workflows/release.yml, deploy/install-server.sh, deploy/upgrade-server.sh, deploy/uninstall-server.sh, deploy/README.md, deploy/REQUIREMENTS.md, README.md, internal/config/testdata/sample.json]
tests: [server, agent, scripts/test-binary-evidence.sh, scripts/test-evidence-converter.sh]
after: [T-0107]
shares: {}
model: {claude: "opus high"}
operator_check: "Verify the measured size/CPU/drop results, stage a receiver-first upgrade, enable binary evidence on one worker, pull/backup/restore/export it, and inventory/convert/verify copied historical files with the published converter/script. Originals remain available for rollback."
---

## Why
The binary format is not complete until both sides, backups, user exports and historical-file
conversion work together and the additional script/binary are downloadable. Gate safe activation
on measured benefit and mixed-version reliability; the earlier storage-savings numbers were only
estimates. See `workflow/design/binary-evidence-storage.md` for release-wide requirements.

## What to build
### Packaging, deployment integration, documentation and benchmarks; no new UI

1. Build the standalone converter with the same version/commit/reproducibility/CGO-off conventions.
   Publish Linux amd64/arm64 and Darwin amd64/arm64 converter assets, `convert-evidence.sh`, docs
   and checksums alongside existing releases. Ensure installed helper locations and standalone
   use are explicit. No network download at converter runtime unless the operator separately asks
   to fetch an asset; no Python or system zstd dependency for converting evidence.
   Keep embedded build provenance independent of checkout location: explicit version/commit/time
   metadata must not conflict with Go's automatic VCS discovery in linked worktrees. Test clean
   checkouts and worktrees; see the observed T-0104 build issue in `preflight-audit.md`.
2. Add isolated install/repeat/upgrade/rollback/uninstall checks for the helper and storage settings.
   Preserve operator configs, data roots, secrets/drop-ins, binary/legacy files and metadata; no
   automatic bulk conversion on install/start/upgrade. Respect package consent and DESTDIR. Remove
   only owned helper binaries on uninstall; leave evidence/conversion outputs by default.
3. Publish receiver-first rollout: compatible server first, metadata/export support, compatible
   agent binaries, capability validation, then opt-in/canary format activation. Fresh final-release
   installations may default to binary only after the same checks; existing fleets require an
   explicit enablement step. Mixed old peers retain original bytes and report incompatibility.
   Document how offline capture continues and how to disable new writes without invalidating
   already-written binary files. No fake automatic downgrade or auto-generated JSON fallback.
4. Document the exact final layout, binary metadata vs packet-decode boundary, retired `/records`
   preview behavior, configuration/defaults/limits, schema evolution, root/hash provenance,
   compression-not-encryption, corruption/recovery, legacy visibility and converter procedure.
   Include copied agent/main/backup/history/loose-file examples, missing metadata mappings,
   storage-space requirement, verification receipts, services-stopped manual cutover and rollback.
   Coordinate independently converted agent/main replicas to prevent duplicate logical evidence.
5. Add `scripts/test-binary-evidence.sh` using synthetic staged roots/agents/remotes only. End-to-end:
   capture -> binary segment+metadata -> interrupted/resumed sync -> opaque archive -> additive
   backup -> restore -> metadata browsing/report -> explicit PCAPNG/CSV/JSON export. Validate
   zero normal packet-block decode and zero JSON packet/manifest/session writes on the enabled
   new path; include legacy transition, converter output and unsupported-peer downgrade scenarios.
   Gate the batch on T-0107's verified multipart logical coverage: an old agent offering an
   original after main conversion and independently converted replicas must not duplicate
   browsing/export counts. Interrupted or partial maps must not hide a complete original.
6. Benchmark fixed synthetic record sets for legacy NDJSON, CBOR alone and CBOR+Zstd. Include empty/
   short records, repetitive/structured and high-entropy/TLS-like payloads, IPv4/IPv6, trimmed/full
   payloads, many flows and concurrent sessions. Keep records/trim/hash policy identical. Include
   all indexes/metadata/receipts in disk totals, CPU, throughput, peak RSS, drops, compressed wire
   bytes, resume overhead and export latency. Record hardware, sample size, settings and commands.
   Test several allowed compression settings; recommend measured defaults, not maximum compression.
   Separately measure source-file grouping, output-segment rolling and compression-block/window
   settings. Report actual internal part counts and packet-vs-index/metadata byte contributions;
   one concatenated input is not proof of one continuous unsegmented encoding. Compare identical
   records/settings when attributing any benefit to grouping. Do not silently relax the reviewed
   bounded format to produce a more favorable result.
7. Report numerical tradeoffs and a release recommendation. Never assert a guaranteed reduction.
   If a workload grows or drops increase, document it and leave feature activation gated until a
   reviewed resolution; do not hide the result by sampling/trimming or omitting metadata overhead.
   Supervisor owns release approval, whole-suite trial merges, task states, version/tag/push.

## Out of scope
No production deployment/conversion, release/tag/push by the doer, retention deletion/cold-tier
build, schema redesign, unrelated workflow/instruction edits, credentials or benchmark claims
from actual sensitive captures. No changes to the archive-preserving upgrade policy.

## Done means
- Downloadable converter + wrapper + checksums are integrated into reproducible release builds;
  local staging demonstrates their documented use and scoped uninstall behavior.
- Full synthetic lifecycle preserves data/metadata and exported results; normal operation performs
  no packet decoding or JSON evidence persistence. Mixed peers and rollback limits are explicit.
- Repeatable benchmark results include the entire storage footprint and CPU/memory/drop tradeoffs;
  rollout/default recommendation follows the measurements. Existing configs are preserved.
- Build, whole relevant test groups, shell syntax/lint and appropriate deployment fixtures pass;
  supervisor runs the final whole suite and reviews reproducibility before any release activation.

## Facts this brief relies on
- Reproducible build entry point: `scripts/build.sh:1`; agent target matrix: `scripts/build-agents.sh:15`.
- Release stages scripts/binaries/checksums: `.github/workflows/release.yml:53`.
- Install config renderer: `deploy/install-server.sh:1250`; existing capture defaults:
  `internal/config/config.go:312`.
- Upgrader excludes archive from copied data backup: `deploy/upgrade-server.sh:635` and preserves
  it during rollback: `deploy/upgrade-server.sh:703`.
- Deployment upgrade documentation: `deploy/README.md:96`.

## Notes for the doer
Read AGENTS.md, enforced rules, shared binary design and predecessor logs/specs. Deployment work
covers install, upgrade, rollback and uninstall together. All fixtures/benchmarks use synthetic
data. Stop on hook refusal; append log + wf footer and commit within touches. Do not update task
state, board or versions. Supervisor publishes only when the reviewed batch passes all gates.
Read `preflight-audit.md` for release/helper staging, rollback ownership and the current
upgrader's isolation limitations before implementing deployment fixtures.
