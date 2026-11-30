---
id: T-0094
title: monitor-flush-1s
state: ready            # draft | ready | running | blocked | review | changes | merged | closed
touches: [internal/monitor/ingest.go, internal/monitor/ingest_test.go, internal/agent/monitor.go,
          web/src/pages/MonitorPage.jsx, web/assets/dist/app.js, web/assets/dist/app.css,
          Fleet_Control_Monitoring_Platform_Architecture.md]
tests: [server]
after: []
shares: {}
model: {claude: "sonnet high"}
operator_check: "Monitor data flushes from the monitor agents to the main server every ~1 second (was 2-3 s), so the Live view updates about once per second. The panel note reads 'Monitors flush every 1 s'. Probe frequency and T-0090 delivery reliability (ack/checksum/idempotency/10-min stall) are unchanged; the flush can never go below the probe interval or below the 1 s floor."
---

## Why

Monitor data is delivered to the main server every **2–3 s** (`MinFlushInterval=2s` / `MaxFlushInterval=3s`
/ `DefaultFlushInterval=2500ms`, `internal/monitor/ingest.go:27-29`), so the Live view lags up to ~3 s. The
operator wants it **more real-time: 1 s**. Lower the flush cadence to 1 second.

## What to build

1. **Flush cadence → 1 s** (`internal/monitor/ingest.go`): set `DefaultFlushInterval = 1 * time.Second`
   and `MinFlushInterval = 1 * time.Second` (the new floor). Keep the clamp logic (`:187`
   `min(max(iv, MinFlushInterval), MaxFlushInterval)`); `MaxFlushInterval` may stay 3 s so a slower value can
   still be configured. The floor stays **1 s** — do NOT allow sub-second (out of scope; it multiplies ack +
   VM-write + WS overhead and gives no gain below the probe interval).
2. Update the comments that say "2–3 s" (`ingest.go:25,101`, `internal/agent/monitor.go:34`) to reflect the
   1 s floor / default.
3. **UI copy** (`web/src/pages/MonitorPage.jsx:1402`): change the KPI note "Monitors flush every 2-3 s" to
   "Monitors flush every 1 s". (Do NOT touch the unrelated response-time band label "2–3 s" in
   `monitorChart.js:42`.)
4. **Architecture doc:** update the flush-cadence references in `Fleet_Control_Monitoring_Platform_Architecture.md`
   (chapter 8 / the "returns every 2–3 s" line) to 1 s.

## Out of scope

- Making the flush interval sub-second, or a new operator-facing setting for it (keep it a constant with a
  1 s floor).
- The probe frequency, T-0090 ack/checksum/idempotency/stall logic, the chart rendering, the job model.

## Done means

- Default + floor flush interval is 1 s; a configured value is clamped to [1 s, 3 s]; Live updates ~1/s.
- The panel note and the architecture doc say 1 s; comments updated.
- No regression to T-0090 delivery (acks still work at the faster cadence).
- `gofmt`/`go vet`/`go build`/`scripts/test.sh server` green (update any test asserting the 2–3 s
  clamp/default); bundle rebuilt (`web/build.sh`).

## Facts this brief relies on

- Clamp + constants: `internal/monitor/ingest.go:27-29` (`MinFlushInterval=2s`, `MaxFlushInterval=3s`,
  `DefaultFlushInterval=2500ms`), clamp at `:187`, flush-timing comment `:25,101`.
- Agent `FlushInterval` comment "clamped to 2-3 s": `internal/agent/monitor.go:33-35`.
- UI note: `web/src/pages/MonitorPage.jsx:1402` ("Monitors flush every 2-3 s"). The "2–3 s" in
  `web/src/lib/monitorChart.js:42` is a response-time threshold band label — unrelated, leave it.
- Delivery reliability (unchanged): T-0090.

## Notes for the doer

- Tiny, focused change — do not refactor the flusher. Verify a flush-interval test still passes with the new
  floor/default (adjust the expected values).
- Confirm the flush never goes below the probe interval in practice (if the flusher already sends only
  accumulated results, a 1 s flush of a 500 ms probe just carries ~2 samples — fine).
