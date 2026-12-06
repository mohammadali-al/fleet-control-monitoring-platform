## Doer entry

Implemented protocol v1 on `/ws/events?live=1` and conditional snapshots at
`GET /api/live/{stream}`. The socket keeps legacy frames available and uses
one reader and a deadline-bound writer. Ready, patch, cumulative acknowledgement
and heartbeat frames carry the subscription or revision information needed to
check delivery order. Snapshots carry a projection epoch and revision, with
operator-bound page tokens and explicit retry on expired cuts.

The `machines` projection reads authoritative machine DTOs and publishes
changes by key, including permanent removals. It compares summary and server
version separately from rows. The Bus coalesces keys without retaining payloads,
and overflow and slow reconciliation rebuild from the owner. Future Go sources
can call `registerLiveStream` from their source file. Append sources can supply
a retained tail and a durable cursor-range read. Expired history is surfaced
when the missing interval cannot be repaired.

Added `useLiveState` to the shared EventsProvider connection. The store shares
demand and snapshots, fences stale requests and socket generations, recovers
gaps or expired cuts, and uses one visibility-aware scheduler. The legacy
fallback protects touched keys and tombstones during GETs. Existing page
adapters remain in use.

During verification, the shell termination fixture exposed a lock inversion
between fleet link polling and the machine event callback. Link sampling now
releases the manager lock before it calls into a link and validates the node
before applying the sample.

## Verification

- `scripts/test.sh server` passed on the final tree with exit 0. Earlier runs
  failed in `TestAgentToRegistryDiskTelemetryRoundTrip` and
  `TestWatchdogEventsForwardedToServer` on separate attempts. Both passed on
  retry. The shell termination fixture passed repeatedly after the lock fix.
- `node --test web/src/lib/liveStore.test.mjs` passed 15 of 15 tests.
- `go test -race ./internal/panel -run '^(TestLive(Socket|Validation|Overflow|Append|Queue|Change)|TestWSShellExplicitTerminateEndsSession$)' -count=3 -timeout=90s`
  passed with exit 0.
- `npm --prefix web run build` passed with exit 0. The repeated build after the
  server suite produced the same embedded bundle SHA-256
  `ce75d759a26a3da8659e13ff54753b36d106e94444d29f84c20df88eb7394e5f`.
- `scripts/build.sh fleet-server` passed with exit 0. The project has no
  configured `check-app` command, so the browser check used headless Chrome
  against an isolated loopback instance. Machines rendered, opened one
  negotiated events socket, requested the legacy machine list, and produced
  zero live subscriptions, live snapshot requests, or runtime errors.
- Stopped the temporary server and browser and removed their fixture directories
  and the local server binary. The existing ignored `web/node_modules` was
  refreshed from the lockfile with `npm ci`.

<!-- wf: commits=HEAD left=- tests=server:pass,live-store:15/15,live-race:pass,build:pass,browser:pass blocked=no -->
