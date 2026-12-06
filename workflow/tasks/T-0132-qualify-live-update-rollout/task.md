---
id: T-0132
title: Qualify live coexistence and enable opt-in automatic canaries
state: draft
touches: [cmd/fleet-server/machine_push_e2e_test.go, deploy/install-server.sh, deploy/upgrade-server.sh, deploy/uninstall-server.sh, deploy/README.md]
tests: [server, agent]
after: [T-0131]
shares: {}
model: {codex: "gpt-6.1-sol high"}
---

## Why

The connection-preserving server switch, automatic campaign, and agent recovery path need to pass together before operators can enable a field cohort.

## What to build

### Backend

Add an isolated mixed-version acceptance scenario using the coexistence and stable-runtime paths. Add deployment preflight for authenticated routing, controller and runtime compatibility, release manifest readiness, in-flight journal compatibility, and a usable previous controller before cutover. Make opt-in available only after prerequisite checks. Document and exercise fresh install, coexistence, idle cohort migration, controller cutover and rollback, emergency pause, reference settings, and uninstall. Preserve operator overrides, credentials, legacy endpoints, active pins, and unresolved transactions. If preserving them is impossible, refuse the live path.

### Frontend

Verify the shipped Machines view during the rollout scenario. No new UI surface or bundle change.

## Out of scope

Live-host testing, enabling auto by default, v1 retirement, replacement of the stable runtime, and partial, delta, or modular updates.

## Done means

- Old server and old agent fixtures stay connected through coexistence. Later controller switches and rollback preserve live agent session identities and running work. A deliberately updated idle node restarts independently.
- Eight mixed-capability nodes exercise both transports, busy deferral, bounded waves, cancellation, and cross-domain progress. Only verified-idle capable nodes start automatically.
- A failed trial restores the previous verified image. Restore failure retains the journal and backup. Controller rollback or campaign pause preserves in-flight outcomes.
- The first Machines GET shows automatic queueing after activation without a manual update action. Subsequent phases appear over pushes.
- Documented fresh install and non-destructive rollback and uninstall are exercised in fixtures. Auto stays opt-in.

## Facts this brief relies on

- `cmd/fleet-server/machine_push_e2e_test.go:52` defines the current integration test for machine pushes.
- `cmd/fleet-server/machine_push_e2e_test.go:91` uses an HTTP test server for the panel and enrollment API.
- `scripts/test.sh:9` includes the server command package and `scripts/test.sh:11` assigns no packages to the e2e group.
- `deploy/install-server.sh:1247` defines the server reference-config renderer.

## Notes for the doer

Use ephemeral services and stores. Put executable acceptance coverage in the server and agent groups. Record unchanged connections, deliberate idle agent restarts, and rollback as separate results.
