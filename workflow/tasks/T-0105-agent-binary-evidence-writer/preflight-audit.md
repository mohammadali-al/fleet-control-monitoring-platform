# Supervisor preflight — T-0105

Read-only audit of `main` at ddb57d6; recheck against the reviewed T-0104 branch before coding.

- `internal/capture/capture_live.go:105` allocates a fixed 4096-packet queue. Make the
  validated buffering limit reach this allocation. Lines 305 and 368 currently share a loss
  counter: distinguish queue overflow from kernel-overrun notifications. A notification is
  not an exact lost-packet count; mark uncertain completeness honestly. Keep the portable
  source factory in `capture_other.go` consistent if its signature changes.
- `internal/config/config.go:335` must include every storage setting in `IsZero`, and
  `internal/agent/config_apply.go:141` must propagate every setting. Fleet already sends the
  whole struct (`internal/fleet/fleet.go:717`), so no fleet-file scope addition is needed.
  Define explicit disabling/reset behavior: an all-zero server config omits the capture
  section and currently selects local settings, which is not an explicit disable request.
- `internal/agent/config_apply.go:111` currently retires the existing capturer before
  constructing its replacement and remembers failed settings. Validate first, preserve
  the working capturer on invalid updates, and allow identical settings to retry after a
  transient failure or capability-pending activation. Report these states distinctly.
- Existing sessions retain their old capturer after reload. Limits and NFLOG allocation
  must span old and new generations; resetting the allocator in a replacement capturer
  (`internal/capture/capture.go:228`) can collide with surviving sessions. Commands must
  retain their existing best-effort execution behavior and session-boundary policy changes.
- Write durable command/session-start metadata before packet capture can lose attribution
  on a crash. Current metadata is persisted at stop (`capture.go:363`). Recover start journals
  and unfinished tails before startup evidence offers (`internal/agent/worker.go:145`).
  Do not use `RebuildSessionManifest` as normal recovery: it rehashes finalized bodies.
- Consume the reviewed T-0104 capability/publication APIs for activation, reconnect and
  downgraded peers. Portable storage must still build on Linux/Darwin amd64/arm64; live
  packet capture remains Linux-only. Do not invent compatibility from transport connectivity.
- Map native typed capture records directly into codec fields; do not JSON-marshal or
  base64-encode each native packet merely to invoke the legacy adapter. Legacy adapters
  remain for old inputs. Preserve meaningful zero TCP sequence/ack/window values and
  protocol-specific absence, full-payload hashes and exact times in the native mapping.

These are refinements of the approved task scope, not permission to change capture policy,
execute on live hosts, or activate the feature fleet-wide.
