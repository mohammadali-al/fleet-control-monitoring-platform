---
id: T-0087
title: monitor-http-skip-tls-verify
state: merged           # draft | ready | running | blocked | review | changes | merged | closed
touches: [internal/probe/http.go, internal/probe/http_test.go]
tests: [server]
after: []
shares: {}
model: {claude: "sonnet high"}
operator_check: "An HTTPS monitor target whose certificate is self-signed / signed by an unknown CA / expired now reports UP (availability + response time) instead of failing with 'tls: failed to verify certificate: x509: ...'. The HTTP(S) probe no longer verifies the certificate chain. The observed certificate details (issuer/subject/expiry) are still captured for display."
---

## Why

The HTTP(S) monitor probe fails on any target whose certificate does not chain to a trusted root:
`status: failed (Get "https://www.ashnasecure.com:443/": tls: failed to verify certificate: x509:
certificate signed by unknown authority)` (operator screenshot). The probe's `http.Transport` uses the
default (verifying) TLS config (`p.TLSConfig` is nil), so an internal-CA / self-signed / expired cert makes
the probe report DOWN even when the host is actually responding. A monitor measures **availability and
response time**, not certificate trust — like the reference `uptime-monitor`, it should not verify the cert.

## What to build

- In the HTTP probe (`internal/probe/http.go`), make the probe's `http.Transport.TLSClientConfig` use
  **`InsecureSkipVerify: true`** so the TLS handshake completes and the request is measured regardless of
  cert trust. Preserve any caller-provided `p.TLSConfig` fields (clone it) but force `InsecureSkipVerify`
  on; when `p.TLSConfig` is nil, use a config with just `InsecureSkipVerify: true`.
- Keep capturing the observed certificate for reporting (`tlsInfo`, `:86`) — issuer/subject/expiry/version/
  cipher stay available; only the trust **enforcement** is dropped, not the visibility.
- Recommended (propose in the change, small): still record whether the cert WOULD have verified (a
  boolean/flag), so the operator can see "cert untrusted" as metadata instead of it being an outright probe
  failure. If this adds non-trivial scope, note it and keep the core skip-verify only.

## Out of scope

- TCP/ICMP/DNS probes, the mTLS control channel between server and agents (unrelated TLS), the panel UI.
- Making skip-verify configurable per job (default/forced is what's asked); a toggle can be a follow-up.
- Changing how results/latency are recorded.

## Done means

- An HTTPS target with an unknown-CA/self-signed/expired cert probes as UP with a real response time; no
  x509 verification failure.
- Certificate details are still captured for display.
- A test covers a TLS server with a self-signed cert: the probe succeeds (and, if the trust-status flag is
  added, reports untrusted).
- `gofmt`/`go vet`/`go build`/`scripts/test.sh server` green.

## Facts this brief relies on

- HTTP probe builds its own transport from `p.TLSConfig.Clone()`: `internal/probe/http.go:19` (field),
  `:39-40` (`http.Transport{TLSClientConfig: p.TLSConfig.Clone()}`), client at `:55`. `TLSConfig` is not
  set by the agent probe runner (`NewHTTP()` leaves it nil) → default verification → the x509 failure.
- Cert details are captured post-handshake in `tlsInfo` (`:86`), independent of verification.
- The reference `uptime-monitor` measures availability without cert verification (operator-cited).

## Notes for the doer

- This is a focused correctness change — keep it to the probe's TLS config; do not touch other probe types
  or the control-plane TLS.
- Use `crypto/tls`/`httptest.NewTLSServer` (self-signed) in the test to prove an untrusted cert now
  succeeds. Verify the existing probe tests still pass.
