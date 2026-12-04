# T-0106 consumer preflight

2026-12-04. Current-source audit before predecessor implementations. Re-audit at
task start, but retain these existing consumer/error paths in acceptance tests.

- `web/src/hooks/useMonitor.js:124` already coerces interval packet values with
  `iv.packets || 0`, before MonitorPage sees them. Add this file to touches and
  preserve missing precision throughout both hook and page.
- Legacy `web/assets/js/live.js:1016` also requests the sessions `/records`
  endpoint; legacy Evidence template is still served at `/evidence.html`. Add
  both files to touches and remove ordinary packet loading there too, rather
  than changing only the SPA while leaving another caller behind.
- `internal/panel/evidence.go` sets download headers then logs export errors
  without an error status/body. A new exporter that rejects before its first
  write can otherwise appear as an empty HTTP-200 download. Test actual HTTP
  status/body for invalid filters, unsupported/corrupt sources and metadata
  overflow. Do not equate a Go exporter error with a successful public failure
  response. Define partial-stream/cancellation behavior explicitly; never claim
  completion merely because a valid packet prefix was emitted.
- Source bytes cannot be decoded into a temporary cache to solve validation.
  Any explicit export preflight is part of that operator request, not normal
  browsing/reporting. Keep ordinary paths guarded by packet-access spies.

The prepared supervisor sample shows exact/unavailable/zero packet cases and
explicit export actions using existing styles. Retain the current Monitor chart
encoding; only availability and its explanation change.
