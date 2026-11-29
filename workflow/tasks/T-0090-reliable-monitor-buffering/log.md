# T-0090 log

## Build (single pass; the operator waived the design-review stop, so there is no review-1.md)

**Protocol.**
- `internal/channel/envelope.go`: new `TypeMonDataAck` (`mon-data-ack`, server -> agent, `MonDataAckPayload{Seq, Session, Sum, OK, Duplicate, Error}`)
  and `TypeMonState` (`mon-state`, agent -> server, `MonStatePayload`).
- Server (`internal/monitor/ingestor.go`, `internal/fleet/fleet.go`): `Ingestor.Process` verifies the checksum, writes to the sinks,
  and only after a successful write returns an OK ack. A checksum mismatch, a bad result list or a write failure returns a NAK
  (same Seq/Session/Sum + reason) and records nothing. The manager sends the ack on the verified link
  (`MonitorAckingIngestor`; an ingest that only implements `Handle` still works and sends no ack).
- Checksum: hex SHA-256 over the compact JSON of `Results` (`monitor.Checksum`). The server hashes the received result bytes
  (`json.RawMessage`), so no re-encoding can disagree. `Batch` gained `Session` and `Sum`. The ack echoes Seq, Session and the sum.
- Agent (`internal/monitor/ingest.go` Flusher): batches are formed once and are immutable (so every re-send is byte-identical),
  kept in a pending list, and sent one at a time, oldest first, waiting for the ack. A batch is dropped only on an OK ack whose
  Seq, Session and Sum all match. A send error, an ack timeout (5 s), a NAK or a mismatching echo leaves it held and the next flush
  re-sends it. `Reconnected()` (called from `onConnect`) abandons a wait on the dead connection and flushes at once.
  `Monitor.handle` routes `mon-data-ack` to `Flusher.HandleAck`.

**Idempotency.**
- Seq-skip: the Ingestor keeps the highest persisted Seq per (agent, session); a re-send at or below it is acked as
  `Duplicate` without a second write. `Session` is a random id per Flusher, so an agent process restart (Seq back to 1) is not
  mistaken for a duplicate.
- Capture-timestamp keys: every sink (each member of a `MultiSink` separately) is wrapped in `idemSink`, which skips samples whose
  (agent, target, type, capture time) it already wrote, remembered 30 min / 500k keys, recorded only after that sink's write
  succeeded. This covers the partial-failure case (the in-memory Series wrote, VictoriaMetrics did not): the re-send adds no
  duplicate to the Series and still reaches the store. Samples with a zero capture time are never skipped.

**10-minute cap.**
- `DefaultMaxUnackedAge = 10m` replaces the count-based silent drop. After each flush the Flusher compares the capture time of
  the oldest un-acked result with now; past the cap it calls `OnState(stalled)`. The Monitor then applies an empty probe config
  (probing stops; the pushed config is remembered and not applied while stalled), logs an error, and sends `mon-state`.
  The Flusher keeps delivering the held backlog; when everything is acknowledged the stall clears, probing resumes and
  `mon-state{stalled:false}` is sent. `mon-state` is also re-sent on every connect.
- `DefaultMaxBuffered = 100_000` stays only as an absolute memory ceiling under the time rule: reaching it also stalls (no drop).
  Only if 2x that many results pile up anyway is the oldest unbatched one dropped, and counted in `Dropped()`.
- Panel: `fleet.MachineInfo.MonitorHealth` (from `mon-state`, in memory, `internal/fleet/monhealth.go`) appears in `/api/machines`;
  `Summary.MonitorsStalled` and a `"<id> monitor stalled"` needs-attention entry; `/api/monitor/live` agents and
  `/api/monitor/config` agents carry `stalled`/`stalled_reason`. `MonitorPage.jsx` shows a red "Monitor stalled" banner (English)
  naming the agents and their waiting results. Bundle rebuilt with `web/build.sh`.

**Decisions taken (defaults from the operator):** in-memory bounded buffer, no on-disk WAL (a buffer is lost on an agent process
restart); an envelope type a peer does not know is ignored (the monitor agent's `handle` default branch), so a version skew degrades to
the old behaviour rather than failing.

**Tests added/updated.** `internal/monitor/ingest_test.go` (ack only after persist and echoed checksum, checksum mismatch NAK,
checksum over awkward JSON, Seq-skip and session reset, partial multi-sink failure with no duplicates, retain until a matching ack and
backfill without duplicates, NAK retry, `Reconnected` interrupt, 10-minute stop, under-cap silent catch-up);
`internal/monitor/jobs_test.go` (fake link now acks like the server; the count-drop test became the memory-ceiling-stalls test;
batches formed during an outage keep their size, so the backlog test expects 4+4+2+2);
`internal/agent/monitor_test.go` (end-to-end stall with a failing store, report on the machine record, backlog not growing while
stalled, recovery and resume; no duplicates after the reconnect backfill);
`internal/fleet/monitor_ack_test.go` (server acks after persist, NAK on failure, no ack for a non-acking ingest, `mon-state` recorded
for monitors only); `internal/panel/monitor_stall_test.go`.

**Checks.** `gofmt -l .` clean, `go vet ./...` ok, `go build ./...` ok, `web/build.sh` ok. `scripts/test.sh server`: all packages ok
except one run of `internal/evidence` `TestCorruptPartialRestartsFromZero` ("served 19986, want 20021"); I changed nothing in evidence
and it passed on four reruns (flaky under load). `go test -race` is clean for every test I added; the existing maneuver/project tests
in `internal/fleet` and `internal/agent` (`TestAgentManeuverOutageContinuationAndRejoin`) report data races in `maneuver.go`, which I did
not touch. `check-app` is not available here, so the visual check of the banner was NOT run and is left for the operator check.

**Notes for the supervisor.**
- A new agent against an OLD server (no acks) will re-send every batch each flush and stall after 10 minutes; this is the
  documented "upgrade together" assumption. An OLD agent against a new server works (the unknown ack is ignored, a batch without Sum is
  accepted unverified).
- VictoriaMetrics only dedupes identical (series, timestamp) writes when `-dedup.minScrapeInterval` is set; the Seq-skip and `idemSink`
  are the primary guards, and the Seq-skip state is in memory (a main server restart forgets it, then only VM-side dedup applies).
- `touches` includes neither `internal/fleet/series.go` nor `observe.go`, so idempotency is done inside the Ingestor (it wraps the sinks it is
  given) instead of in `Series.Write`.
- Not in `touches` but new files: `internal/monitor/ingestor.go`, `internal/fleet/monhealth.go`, `internal/panel/monitor_stall.go`.

<!-- wf: commits=29e699e left=- tests=server:pass blocked=no -->
