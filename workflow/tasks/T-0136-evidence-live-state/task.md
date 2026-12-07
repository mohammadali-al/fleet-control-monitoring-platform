---
id: T-0136
title: evidence-live-state
state: merged
touches: [internal/fleet/observe.go, internal/fleet/fleet.go, internal/evidence/archive.go, internal/evidence/sync.go, internal/evidence/binary_sync.go, internal/panel/evidence.go, web/src/pages/EvidencePage.jsx, web/assets/dist/app.js]
tests: [server]
after: [T-0135]
shares: {}
model: {codex: "gpt-6.1-sol high"}
---

## Why

Evidence repeatedly loads sync status and scans session metadata during pulls. Broad machine and command events also fetch both sets of data and can cause duplicate session requests.

## What to build

### Backend

- Register `evidence.sync`, `evidence.sessions` and `evidence.manifest` with T-0133. Reuse the archive-change signal from T-0134 for legacy and binary commits, manifest imports and backup restores, including partial application. Publish affected session, manifest and total changes as the archive becomes visible. Use stable keys for machine/session and manifest entries. Coalesce committed changes with a bounded delay, including during a continuous transfer.
- Publish per-machine sync transitions and outcomes from explicit pulls and idle pushes, and changed worker connection and archive totals. Expose a syncer signal when an idle offer is accepted and use its completion callback for every accepted path, including an idle offer that delegates to a binary pull. Tie transitions to the accepted transfer so a late callback cannot overwrite a newer pull. Use command metadata changes for affected archived session rows only. Sample archive disk pressure centrally on a slow cadence and publish actual changes from intake checks. Distinguish archive unavailable, rejected transfer, missing manifest and empty results.
- Reuse the existing metadata-only DTO and server filtering semantics for `q`, `machine` and `kind`. Send upserts and removals when filter membership changes. Bound large snapshots with revision-consistent pages, keep all results reachable, and share source computation across equivalent scopes. Keep the existing Evidence HTTP contract for legacy clients and explicit exports.

### Frontend

- Use the shared subscriptions for sync, filtered sessions and the selected manifest. Key the cache by normalized filters and manifest machine. Keep the 250 ms user-input debounce for search and use immediate scope changes for the other filters. Fence late data and errors across filter/manifest A→B→A, and keep the open session detail current by row identity. Route Sync-tab activation and post-pull feedback through the same reconciliation path.
- Remove the 2 s pull polling, cascading sessions/manifest requests and broad event debounce on the supported path. Use only the adapter for each negotiated topic and retain the legacy adapter for unsupported topics. Preserve pull controls and feedback, filter choices and explicit downloads.

## Out of scope

Packet decoding, export formats, archive retention policy and changes to the agent sync protocol.

## Done means

- Explicit pulls, idle pushes, transfer rejection, partial and binary commits, backup import, disk pause/recovery and linked command metadata update the appropriate rows and manifest. Unrelated machine telemetry or command exits cause no full-archive reads or browser refresh GETs.
- Verify initial and reconnect snapshots, restore with partial results, unsupported metadata, a late filter/manifest response, and large archive paging with no silent omissions. The existing user-driven search and export paths still work.

## Facts this brief relies on

- `web/src/pages/EvidencePage.jsx:203–234` uses each sync response to decide whether to reload sessions or the selected manifest. `web/src/pages/EvidencePage.jsx:259–296` shows the 2 s poll and the 250 ms event debounce.
- `internal/panel/evidence.go:103–117` reads search input, command metadata and online state. `internal/panel/evidence.go:155–184` preserves unknown counts, filters, sorts and returns session rows.
- `internal/panel/evidence.go:249–276` composes worker sync totals and the disk guard. `internal/panel/evidence.go:329–359` returns the selected manifest and its metadata.

## Notes for the doer

Use binary and legacy evidence fixtures. Run `scripts/test.sh server` and `npm --prefix web run build`. Verify and commit regenerated `web/assets/dist/app.js` with the task changes. Record the cross-tab, filter and network checks in the task log.
