---
id: T-0123
title: enrolled-table-stop-per-event-refetch
state: merged           # draft | ready | running | blocked | review | changes | merged | closed
touches: [web/src/pages/MachinesPage.jsx, web/assets/dist/app.js]
tests: []
after: [T-0122]
shares: {}
model: {codex: "gpt-6.1-sol high"}
operator_check: "During a mass agent update (or any burst of machine state changes), the Machines page no longer fires a stream of GET /api/enroll/machines requests. The token-enrolled table still updates: a newly enrolled agent appears (within the ~15s poll / its own pending-token status poll), and a detached/decommissioned/deleted token-machine disappears promptly. No /api/machines or /api/enroll/machines storm in the Network tab."
---

## Why
After T-0122 shipped, the main machine list no longer refetches per event — but the operator still
sees rapid `GET /api/enroll/machines` during "Update all". Cause: the **token-enrolled table** in
`MachinesPage.jsx` refreshes on EVERY `machine` push via TWO per-event calls in one `useEvents`
handler (lines 1367-1375):
- `refreshEnrolledSoon()` → `GET /api/enroll/machines` (300ms-debounced), and
- `checkEnrollToken()` → when a minted token's `enrollOutcome` is already `used`, its `used` branch
  calls `refreshEnrolled()` again (another GET), so filtering only the first call would leave the
  amplification active.

During a mass update, agents emit a flood of `machine` state-change snapshots (applying → restarting →
new version), so both fire repeatedly → the `/api/enroll/machines` storm. T-0122 deliberately left this
path out of scope; this task closes it with the same reliability bar.

**Verified by the T-0122 Codex session** (resumed with full context): "new enrollment id" detection is
NOT reliable here (there is no synchronous previously-seen-id tracker; `enrolled_via:"token"` is on
every token snapshot, not a fresh-enrollment marker), so do NOT attempt new-id detection. The safe
minimal fix is **removal-selective invalidation** + rely on the existing 15s enrolled-table poll and the
3s pending-token status poll for everything else.

## What to build
**Frontend only. Implement directly** (one handler change; no UI sample).

Replace the `useEvents(...)` block at `web/src/pages/MachinesPage.jsx:1367-1375` (currently calling both
`refreshEnrolledSoon()` and `checkEnrollToken()` on every `machine` message) with:

```jsx
useEvents(
  (msg) => {
    if (
      msg?.type === 'machine_removed' ||
      (msg?.type === 'machine' &&
        msg.machine?.enrolled_via === 'token' &&
        msg.machine.removed)
    ) {
      refreshEnrolledSoon();
    }
  },
  refreshEnrolled
);
```

This drops BOTH per-event calls and refetches the enrolled table only on an enrollment-removal event:
- `machine_removed` (permanent registry delete — tombstone), and
- a `machine` snapshot for a token-enrolled machine with `removed: true` (detach / decommission, which
  `enroll.Detach` publishes as a `machine` snapshot via `PublishMachine`, NOT as `machine_removed`).

Optionally update the comment at line 1313 to:
`// Enrolled machines: polling + removal invalidation; token consumption is checked separately.`

Then **rebuild and commit the embedded SPA bundle**: run `npm --prefix web run build` and commit the
regenerated `web/assets/dist/app.js` (it is `go:embed`-served; there is no CI rebuild, so the change is
not live until the bundle is committed — see T-0121's miss).

## Out of scope — leave EXACTLY as-is
- `refreshEnrolled` (1314), `refreshEnrolledSoon` debounce (1326), the bootstrap + 15s interval
  (1335-1341), the pending-token status effect with its 3s poll (1361-1365, still calls
  `checkEnrollToken`), the hello/recovery callback (`refreshEnrolled`), and the post-local-action
  refresh (Stop/Detach, ~1870). Do NOT remove or rewire any of these.
- Do NOT add T-0122-style request-supersession to `refreshEnrolled` (eventual polling recovery is
  acceptable here; that is a larger change and not this task).
- No change to `useMachines.js`, `useMachineDetails.js`, `events.jsx`, any Go/server/API/wire code, or
  the main machine list/drawer.
- Do NOT attempt "new enrollment id" detection or add an id tracker.

## Done means
- The `useEvents` machine-event handler for the enrolled table calls `refreshEnrolledSoon()` ONLY on
  `machine_removed` or a token-machine `removed:true` push; it no longer calls `checkEnrollToken()` or
  refetches on ordinary `machine` state/telemetry/update-progress pushes.
- A mass update produces no `/api/enroll/machines` burst; the enrolled table still: shows a newly
  enrolled agent (via the 15s poll and, for a token minted in this tab, the 3s pending-token poll),
  and removes a detached/decommissioned/deleted token-machine promptly.
- `npm --prefix web run build` succeeds and the regenerated `web/assets/dist/app.js` is committed.
- No other behavior changed.

## Facts this brief relies on
- `MachinesPage.jsx`: `refreshEnrolled` → `GET /api/enroll/machines` `:1314-1316`; `refreshEnrolledSoon`
  300ms debounce `:1326-1332`; bootstrap + `setInterval(refreshEnrolled, 15000)` `:1335-1341`;
  `checkEnrollToken` (`used`→`refreshEnrolled()`) `:1346-1359`; pending-token 3s status effect
  `:1361-1365`; the target `useEvents` handler calling `refreshEnrolledSoon()` + `checkEnrollToken()`
  on every `machine` msg `:1367-1375`; enrolled table render `~:2763`; post-action refresh `~:1870`.
- Push payload (`registry.Machine` embedded in the pushed snapshot): `enrolled_via` is
  `json:"enrolled_via,omitempty"` (`internal/registry/registry.go:150`); `removed` is
  `json:"removed,omitempty"` (`:161`). Detach publishes a `machine` snapshot with `removed:true` via
  `PublishMachine` (`internal/enroll/enroll.go` Detach); permanent delete publishes `machine_removed`.
- `web/assets/dist/app.js` is `go:embed`-served (`web/embed.go`); rebuilt by
  `npm --prefix web run build` (= `node web/build.mjs`, esbuild). No CI rebuild.

## Notes for the doer
- Read `AGENTS.md` and `workflow/rules/enforced.md` first. Stay within `touches`. If any cited
  file/line/symbol does not match, STOP and report. A hook refusal = stop.
- This is a single-handler change plus a bundle rebuild. Do not refactor anything else.
- Self-check: `npm --prefix web run build` must succeed; confirm `web/assets/dist/app.js` changed and
  commit it. No JS unit-test group exists. Record results in `log.md`.
- Append a `log.md` entry ending in the `wf:` footer; commit inside `touches`. Author
  `mohammadali-al <bierellow@gmail.com>`, trailer `Co-Authored-By: Claude Opus 4.8 <noreply@anthropic.com>`.
  Do NOT merge, push, or change `state:`.
