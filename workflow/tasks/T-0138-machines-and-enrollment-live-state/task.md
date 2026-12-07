---
id: T-0138
title: machines-and-enrollment-live-state
state: merged
touches: [cmd/fleet-server/enroll.go, internal/enroll/api.go, internal/enroll/enroll.go, internal/enroll/tokens.go, internal/fleet/fleet.go, internal/panel/api.go, internal/panel/ws.go, web/src/lib/api.js, web/src/hooks/useMachines.js, web/src/pages/MachinesPage.jsx, web/assets/dist/app.js]
tests: [server]
after: [T-0137]
shares: {}
model: {codex: "gpt-6.1-sol high"}
---

## Why

The enrollment table has its own refresh loop and a minted token has a separate status loop. The shared store can replace both and take over the already push-first machine registry.

## What to build

### Backend

- Register `enroll.machines` with T-0133 and expose whether enrollment is enabled in the operator panel, including disabled versus supported-but-empty. Reuse the enrollment endpoint's attached token-machine projection, explicit online/stopped semantics, row order and specs. Reconcile from authoritative enrollment and registry state on enroll, stop/start, reachability, detach, decommission and permanent delete. Coalesce only meaningful row revisions from machine events.
- Register private `enroll.token` status. Add an opaque, unguessable observation handle to the operator mint response without altering the existing code or redemption credential. Check the handle and issuing operator against the authenticated panel identity for both subscription and recovery GET. In an installation with the existing shared operator identity, the handle remains required as a private capability. Pass it in the authorized subscription request and an HTTP header, over the existing protected operator paths. Keep the handle, code and secret out of URLs for the new protocol, broadcast frames and logs, and reject mismatched or unauthorized scopes.
- Publish used and its machine ID after successful redemption commits. Expire pending tokens at the server deadline even without a new machine event. Make terminal used/expired status recoverable for a bounded grace period, then release the handle and any cache or timer state. Fence token expiry against concurrent redemption so a terminal state never regresses. Keep the legacy HTTP endpoints, token/lifetime semantics and enrollment TLS listener compatible.

### Frontend

- Move `useMachines` onto T-0133's `machines` stream while preserving its return shape, immediate row updates, summary, server version, manual refresh, row-menu behavior and local relative ages. Use the same stream for existing callers across routes. Keep T-0135's drawer contract and immediate list seed.
- Replace enrollment table polling and event refetches in `MachinesPage`'s `refreshEnrolled`, `refreshEnrolledSoon` and `checkEnrollToken` paths with `enroll.machines` and private `enroll.token`. Observe only the current pending token. Retire the 15 s table interval, the 3 s token interval and any machine-event token check on the supported path. Release the token subscription after terminal state, new mint or unmount and fence a late response from the previous token. Keep the 1 s local expiry display, disabled enrollment presentation and action feedback. Use the sole legacy adapter for unsupported topics or a legacy mint response without a handle. Use the common recovery path after an action without subscribing twice.

## Out of scope

Onboarding UX, the agent update-flow redesign and changes to token redemption credentials.

## Done means

- Verify cross-tab enrollment, stop/start, detach and delete, a redemption before subscribe, two tokens in sequence, scheduled expiry and reconnect across either terminal state. Verify deletion during snapshot and absence of resurrection. Cover unsupported and disabled enrollment, and prevent token observation by a different authenticated operator.
- During a fleet update, unrelated machine frames do not cause table or token-status GETs. The main table and drawer remain current, and pending-only scope and bounded handle cleanup are verified.

## Facts this brief relies on

- `web/src/hooks/useMachines.js:102–108` has the registry safety check. `web/src/hooks/useMachines.js:134–138` exposes the pause callback and current hook return shape.
- `internal/enroll/api.go:111–128` returns mint data and exposes token status by code. `internal/enroll/api.go:141–146` returns the enrolled table.
- `internal/enroll/enroll.go:294–305` publishes after enrollment. `internal/enroll/enroll.go:377–397` defines attached token-machine membership and explicit online/stopped fields.
- `internal/enroll/tokens.go:147–161` records redemption after registration succeeds. `internal/enroll/tokens.go:173–191` returns the pending, used or expired status.
- `cmd/fleet-server/enroll.go:91–101` wires enrollment machine publication. `cmd/fleet-server/enroll.go:116–132` mounts the operator API and gates optional enrollment.

## Notes for the doer

Check whether T-0123 landed before editing its handler. Both starting versions are supported. Run `scripts/test.sh server` and `npm --prefix web run build`. Verify and commit regenerated `web/assets/dist/app.js` with the task changes. Record the request-count, privacy and fallback checks in the task log.
