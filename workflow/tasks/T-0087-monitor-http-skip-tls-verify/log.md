## 2026-11-29 — T-0087 monitor-http-skip-tls-verify

- `internal/probe/http.go`: updated `HTTP.Probe` so `http.Transport.TLSClientConfig` clones `p.TLSConfig` when set (or creates `&tls.Config{}` when nil) and sets `InsecureSkipVerify: true` without mutating the caller's config. Certificate details (`Version`, `Cipher`, `ALPN`, `Subject`, `Issuer`, `NotAfter`, `DNSNames`) continue to be captured in `tlsInfo(resp.TLS)`.
- Optional cert-trust flag omitted: `TLSInfo` is defined in `internal/probe/probe.go` (outside this task's `touches`), so adding a "would-have-verified" boolean was left out to keep the change strictly inside `touches` and focused on core skip-verify; can be added as a small follow-up if needed.
- `internal/probe/http_test.go`: added `TestHTTPProbeSkipsTLSVerify` (self-signed `httptest.NewTLSServer`, nil `TLSConfig`, verifies `OK` + status 200 + captured `TLS` details), `TestHTTPProbeExpiredCert` (expired self-signed cert still reports `OK` and captures `NotAfter`), and `TestHTTPProbePreservesAndClonesTLSConfig` (preserves `MinVersion` and leaves caller `TLSConfig.InsecureSkipVerify` false).
- `internal/probe/probe_test.go` (in the `server` test group): updated the untrusted-cert subcheck in `TestHTTPSProbeTLSInfo` to assert that `NewHTTP().Probe` now succeeds and captures `TLS` info rather than failing.
- Self-check: `gofmt -l .` clean, `go vet ./...` ok, `go build ./...` ok, `bash scripts/test.sh server` green (all packages passed), `go test -v ./internal/probe` all 13 tests passed.

<!-- wf: commits=468dc80 left=- tests=server:pass blocked=no -->
