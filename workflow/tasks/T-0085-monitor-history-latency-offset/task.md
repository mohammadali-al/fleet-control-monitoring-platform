---
id: T-0085
title: monitor-history-latency-offset
state: ready            # draft | ready | running | blocked | review | changes | merged | closed
touches: [internal/monitor/store.go, internal/monitor/store_test.go]
tests: [server]
after: []
shares: {}
model: {claude: "sonnet high"}
operator_check: "The Monitor → History tab loads instead of erroring. Against VictoriaMetrics 1.157.0 the query_range request no longer sends latency_offset=0s (which VM rejects as out of range [1ms …]); it sends the minimum allowed 1ms, so fresh data still shows and History renders."
---

## Why

Every Monitor History query fails against VictoriaMetrics 1.157.0 with HTTP 400:
`latency_offset=0ms is out of allowed range [1ms ... 3153600000000ms]` (operator screenshot). The
VM `query_range` call sets `latency_offset=0s` to bypass VM's default ~30s ingestion-lag offset so
recent samples show immediately — but VM **forbids exactly 0** (minimum is 1ms). The bug has been latent
since the VM store landed (T-0055); it only surfaces now that a real VM 1.157.0 is running (older VM
accepted `0s`). History is completely broken as a result; Live is unaffected (it reads the in-memory
buffer, not VM).

## What to build

- In `internal/monitor/store.go`, change the `query_range` parameter `latency_offset` from `"0s"` to the
  minimum VM accepts, `"1ms"` (`store.go:459`). A 1ms offset is negligible — data stays effectively fresh —
  and it satisfies VM's `[1ms … ]` range so the query no longer 400s.
- Add/extend a test in `internal/monitor/store_test.go` that asserts the `query_range` request carries
  `latency_offset=1ms` (and never `0`/`0s`) — e.g. via the existing httptest-backed VM store test that
  inspects the outgoing query params.

## Out of scope

- Any other query parameter (`nocache`, `step`, the selector), the live path, ingest, storage, retention.
- The `agg=min|max` history wrapping or any chart/front-end change.

## Done means

- `latency_offset` is `1ms`; a test fails if it is ever `0`/`0s` again.
- `gofmt -l .` clean, `go vet ./...`, `go build ./...`, `scripts/test.sh server` green.

## Facts this brief relies on

- The offending line: `internal/monitor/store.go:459` (`params.Set("latency_offset", "0s")`), inside the
  `query_range` path (`:458` sets `nocache=1`, request built at `:461`).
- History uses VM `query_range`; Live uses the in-memory buffer (not VM), so only History is affected.
- Error text confirms VM's allowed range is `[1ms ... 3153600000000ms]`.

## Notes for the doer

- This is a one-line correctness fix plus a guarding test — keep it minimal, do not refactor the query
  builder. Verify the existing `store_test.go` already stands up an httptest server that captures the
  request URL/params; reuse it rather than adding new scaffolding.
