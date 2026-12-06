---
id: T-0126
title: Publish immutable platform images and pin all update transfers
state: draft
touches: [scripts/build.sh, scripts/build-agents.sh, internal/config/config.go, internal/fleet/open.go, internal/fleet/update.go, internal/enroll/enroll.go, internal/enroll/server.go, cmd/fleet-server/enroll.go, deploy/README.md]
tests: [server]
after: [T-0125]
shares: {}
model: {codex: "gpt-6.1-sol high"}
---

## Why

Dispatch, HTTP reads, and chunk reads can repeat full-image hashing and reopen mutable paths. An active update needs one stable identity and one source of bytes.

## What to build

### Backend

Emit a release manifest from the trusted build output and provide a signing and import path. Bind release version, OS, architecture, exact size, and SHA-256 to each executable. Validate the signature, executable format and architecture, and release version binding without executing imported files. Use release metadata produced by the build for cross-platform version validation. At import, hash while copying to a private object, flush it, and publish it atomically under its digest. Publish the release mapping after every advertised image is present. Refuse an incomplete release or unknown platform at resolution.

Use one catalog for manager dispatch and enrollment-side download serving. Retain the selected digest for the lifetime of an update request. Newly dispatched v1 HTTP requests carry the pin in the existing URL field. Look up v1 chunks by authenticated machine and request ID. Preserve the existing HTTP route, checksum response format, TLS, and chunk envelope. Serve known pinned ranges from the immutable object without rehashing. Keep old platform-only URLs on their original release until the affected operations settle, or drain those operations before switching the mapping. Preserve pins and open streams across publication and controller cutover.

### Frontend

None. The existing update UI remains usable.

## Out of scope

Durable operation scheduling, v2 messages, partial resume, compression, external caches, and changes to token enrollment.

## Done means

- A published object is hashed once on import. Repeated dispatches, HTTP downloads, and chunk requests add zero full-image server hashes.
- A release change during an old transfer cannot change its bytes. The old object survives both active pins and open streams.
- Missing platforms, wrong architecture, invalid release metadata, and bad size or digest fail before dispatch.
- Legacy clients still download and finish an update through both transports.

## Facts this brief relies on

- `scripts/build.sh:17` stamps the release version via linker flags.
- `scripts/build-agents.sh:27` produces platform-specific images using GOOS and GOARCH.
- `internal/enroll/server.go:334` hashes the selected path in `ResolveBinary`.
- `internal/enroll/server.go:381` separately opens that path to serve HTTP.
- `internal/fleet/update.go:515` resolves the binary in the channel chunk handler.

## Notes for the doer

Keep signing keys out of the running server and test fixtures use test-only keys. Place catalog and import helpers in new files. T-0127 supplies durable operation references to the catalog.
