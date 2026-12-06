---
id: T-0133
title: live-state-pipeline
state: merged
touches: [internal/fleet/bus.go, internal/fleet/fleet.go, internal/panel/server.go, internal/panel/api.go, internal/panel/ws.go, web/src/App.jsx, web/src/lib/events.jsx, web/src/lib/api.js, web/assets/dist/app.js]
tests: [server]
after: [T-0122]
shares: {}
model: {codex: "gpt-6.1-sol high"}
---

## Why

Give the panel one way to receive live state and recover missed delivery. The machine registry already merges pushes with snapshots. Each view needs that behavior, with a way to detect a missed frame and establish which server revision a snapshot represents.

## What to build

### Backend

- Extend the existing socket at `/ws/events?live=1`. Advertise the protocol version and supported streams on opted-in hello. Preserve the exact hello and event shapes of unqualified `/ws/events`, alongside the existing GETs and dedicated sockets. Keep legacy messages available to legacy listeners on an opted-in connection. Accept validated subscribe, unsubscribe and cumulative acknowledgement messages only on negotiated connections. Use one reader and a serialized, deadline-bound writer. Validate stream/scope, authorize each scoped subscription and snapshot as the corresponding operator endpoint would, and keep private scopes out of broadcasts and logs.
- Register a subscription before sending its ready frame with subscription ID, epoch and revision. Serve `GET /api/live/{stream}` with validated scope, a snapshot stamped with the epoch and revision of the exact state returned, and conditional revalidation. Produce patches keyed by entity or append record with subscription ID, epoch, base revision and resulting revision. Keep a stream's projection commit, revision assignment and delivery order coherent. Use owned projections or a source-owned cursor for snapshots and patches. Support scoped pages from a consistent cut for large snapshots, with expiring page tokens and explicit retry if the cut is gone.
- Reuse the fleet Bus for nonblocking dirty signals from state owners. Build only relevant keys, compare projected values, and coalesce with a bounded maximum delay during continuous changes. Read current owner state rather than reapplying a stale notification payload. A change during a projection pass schedules another pass. A dropped dirty-signal subscriber rebuilds from the source before claiming current state. Support latest-value upserts and removals and bounded replay or cursor recovery for append streams. Never acknowledge or silently discard a missing range. Report expired append history when no durable source can repair it. Set explicit limits on scopes, frame bytes, queued/outstanding bytes, replay and snapshot paging. Use ordered heartbeat revision heads and deadlines to detect a silent stall; turn overflow into an explicit reset or reconnect.
- Register `machines` as the reference stream. Reuse the machine list DTO, authoritative machine reads, summary and server version. Derive dirty keys from machine changes and permanent removals, coalesce relevant rows and keep summary/version independent of row churn. Refresh pull-only or time-derived fields through slow reconciliation. Provide a stream registration entry point so later tasks can add source projections in their own Go files.

### Frontend

- Add one React store and provider on the existing EventsProvider connection. Expose `useLiveState(stream, params, { enabled, select })` returning `{ data, status, error, refresh }`, backed by stable snapshots for `useSyncExternalStore`. Share normalized keys by supported scope and operator session. Reference-count active demand, bound and expire inactive cache entries, and unsubscribe/cancel when unused.
- Fetch the bootstrap snapshot after ready, buffer bounded patches during bootstrap, and apply only patches contiguous after the installed revision. A late subscriber still bootstraps. Ignore duplicates and snapshots below the installed revision. On reconnect hello, gap, overflow, epoch change or a missed heartbeat, mark data stale and resubscribe/reconcile from bounded replay or a fresh snapshot. Refetch a missing append range where available. Keep last accepted data visible during transient failures and distinguish stale, unavailable and authoritative empty state.
- Fence every result, including errors and 404s, by scope generation, socket/epoch and request ID. Coalesce ordinary refreshes into the in-flight request, cancel superseded work and guard against A→B→A and unmount races. Apply continuous push during safety refresh without stale overwrite or resurrected deletions. Keep fetch-owned fields from starving during row bursts. Use one scheduler with a jittered conditional 30 s safety check per distinct active key, visibility gating and one request in flight per key. A visibility return reconciles stale keys once. A provisional HTTP bootstrap is allowed if the socket cannot reach ready within a deadline; it must still reconcile after the first ready.
- Select a sole adapter per topic based on negotiated capability. On older servers or missing topics, use the existing GET/push adapter with request supersession and per-key touch/tombstone protection for unversioned snapshots. A transient failure of a negotiated stream triggers recovery without also starting a legacy poller. Do not send subscription messages to an unadvertised server. Keep `useEvents(onEvent, onReconnect)` semantics and existing page adapters during this task.

## Out of scope

Page cutovers, agent transport changes, update scheduling and a durable general event log.

## Done means

- Old client/new server and new client/old server fixtures work, including exact legacy hello and event shapes, mixed legacy/new listeners, a missing topic, and snapshot authorization parity.
- Forced races verify late subscribers, deletion and insertion during bootstrap, out-of-order success/error/404, A→B→A, a lost notification, quiet socket stalls, lag, reconnect and epoch change. Tests cover no resurrection, no starvation, explicit stale state and convergence.
- Two consumers of a key share the socket, subscription, cache, bootstrap and slow safety schedule. Burst tests show bounded memory, queues, frames, requests and recovery. No existing page changes mode until its migration task.

## Facts this brief relies on

- `internal/panel/ws.go:120–141` registers a Bus subscription before hello and closes the socket if the subscription closes.
- `internal/fleet/bus.go:29–36` sets the 4,096-event buffer. `internal/fleet/bus.go:81–95` drops a lagging subscription without blocking on its channel.
- `cmd/fleet-server/machine_push_e2e_test.go:166` asserts a one-field hello.
- `internal/panel/api.go:184–199` returns the machine list, summary and server version.
- `web/src/App.jsx:54` mounts EventsProvider above the routes. `web/src/lib/events.jsx:20–41` opens the socket and calls reconnect listeners once on hello.
- `web/src/hooks/useMachines.js:68–74`, `web/src/hooks/useMachines.js:90–108` and `web/src/hooks/useMachines.js:111–132` show the request fence, per-ID protection, 30 s check and direct upsert/removal handling.

## Notes for the doer

Follow AGENTS.md and workflow/rules/enforced.md. Use deterministic Node store tests and Go socket fixtures. Run `scripts/test.sh server` and `npm --prefix web run build`. The app bundle is embedded by Go. Verify and commit regenerated `web/assets/dist/app.js` with the task changes, and record checks in the task log.
