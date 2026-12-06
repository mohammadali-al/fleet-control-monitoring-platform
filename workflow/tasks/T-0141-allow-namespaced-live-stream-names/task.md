---
id: T-0141
title: allow-namespaced-live-stream-names
state: merged
touches: [internal/panel/live.go, internal/panel/live_ws.go, internal/panel/live_test.go, web/src/lib/liveWire.js, web/src/lib/liveStore.test.mjs, web/assets/dist/app.js]
tests: [server]
after: [T-0133]
shares: {}
model: {codex: "gpt-6.1-sol high"}
---

## Why

The live-state migration tasks (T-0134–T-0140) register and subscribe to namespaced stream names with a
dot separator — `monitor.samples`, `monitor.config`, `monitor.overlays`, `commands.list`,
`commands.output`, and similar. The T-0133 pipeline validates a stream name with `liveToken`, which
rejects `.`, so every migration task is blocked at registration and subscription. `liveToken` is also
used for opaque IDs, epochs, scopes and page tokens, which must stay strict — so the fix is a dedicated
stream-name validator, not a loosening of `liveToken`.

## What to build

### Backend

- Add a dedicated stream-name validator in `internal/panel/live.go` (next to `liveToken`) that accepts a
  dotted namespace: one or more segments joined by single dots, each segment the existing token grammar
  (lowercase letters/digits/`_`/`-`), no leading/trailing/doubled dot, total length bounded (<=48).
- Use it for the stream name only: `liveRegistry.register` (`live.go:108`, currently
  `liveToken(source.name, 48)`) and the `live_subscribe` check (`live_ws.go:43`, currently
  `liveToken(m.Stream, 48)`).
- Do NOT change validation of `m.ID`, `m.Epoch`, `m.Scope`, or page tokens — those keep `liveToken`.
- `machines` (the current reference stream) must still register and resolve unchanged.

### Frontend

- In `web/src/lib/liveWire.js` (`describeLiveKey`, line ~50), relax the stream regex from
  `/^[\w-]{1,48}$/` to the same dotted-namespace grammar (segments of `[\w-]` joined by single dots,
  no leading/trailing/doubled dot, total <=48). Everything else in `describeLiveKey` stays.

## Out of scope

Registering any new stream, any page migration, scope/ID/epoch grammar, and all other pipeline behavior.
No new streams are added here — only the name grammar is widened.

## Done means

- `register` and `live_subscribe` accept `a.b` / `a.b.c` style names and still accept `machines`.
- Dotted names are rejected for IDs, epochs, scopes and page tokens (unchanged `liveToken`).
- Invalid names rejected: leading/trailing dot, doubled dot, empty segment, over-length, illegal chars.
- Go tests in `internal/panel/live_test.go` and Node tests in `web/src/lib/liveStore.test.mjs` cover
  accepted dotted names and the rejected cases, server/client consistent.
- `scripts/test.sh server` and `npm --prefix web run build` pass; regenerated `web/assets/dist/app.js`
  committed with the change.

## Facts this brief relies on

- `internal/panel/live.go:504` defines `func liveToken(s string, max int) bool`.
- `internal/panel/live.go:108` validates `source.name` with `liveToken(source.name, 48)` in `register`.
- `internal/panel/live_ws.go:38,43,44,48` use `liveToken` for `m.ID` (48), `m.Stream` (48) and `m.Epoch`
  (32); only the `m.Stream` check at line 43 changes.
- `internal/panel/live_snapshot.go:74` uses `liveToken(page, 32)` for page tokens — unchanged.
- `web/src/lib/liveWire.js:50` validates the stream with `/^[\w-]{1,48}$/` in `describeLiveKey`.

## Notes for the doer

Keep the Go and JS grammars identical so server and client agree. Add focused tests, do not restructure
the validators. Run `scripts/test.sh server` and `npm --prefix web run build`; verify and commit the
regenerated bundle. Record checks in the task log.
