# T-0106 log

## 2026-12-05 - backend (steps 1-5) + sample review (step 6), stopped at frontend gate

Based on current `main` (T-0102/0103/0104/0105 merged). Read AGENTS.md, enforced
rules, the binary-evidence-storage design and the predecessor code
(`internal/evidenceformat`, `internal/evidencestore`, `internal/evidence`).
Synthetic fixtures only; no real evidence, credentials or CA were read. No hook
refusal occurred.

### Delivered behavior (backend)

- **One streaming export reader** (`internal/evidence/export_reader.go`): the
  export `walk` now dispatches each segment by validated container magic
  (`evidenceformat.IsContainer`, new `internal/evidenceformat/detect.go`), never
  by file name. A finalized `.fev` container is decoded through the format's
  bounded `NewPacketReader` (records converted to `capture.Record` via the legacy
  DTO bridge, which rejects unrepresentable binary extensions rather than losing
  them), then `Finish` verifies the container/packet-directory/index/footer;
  legacy NDJSON reads as before. Corrupt/unsupported input fails explicitly
  (regression `TestCorruptBinaryExportFailsExplicitly`), never a silent success.
  Filters, record order and payload-prefix/trim semantics are preserved; the old
  "unsupported compression" rejection of zstd containers is gone. A private
  per-export scratch dir holds only the bounded container index and is removed on
  return/cancellation (`TestExportLeavesNoScratch`) — no decoded JSON cache, temp
  archive or mirror.
- **PCAPNG/CSV/JSON** remain the user-selected streamed outputs and now work for
  both formats, carrying the T-0102 command/session metadata already wired into
  the writers.
- **Legacy unknown-membership session export**: `Selector.candidate` includes a
  segment whose membership is not finalized as a decode-and-filter candidate, so
  a session export never silently omits a legacy segment that could hold matching
  packets (`TestLegacySessionExportIncludesUnknownMembership`); finalized binary
  membership is still trusted (`TestSessionExportSkipsNonMatchingBinarySegment`).
  `Selector.overlaps` now treats a zero (unknown) manifest time bound as
  non-excluding, fixing windowed export/query of binary segments whose bounds
  live in the container, not the manifest entry.
- **Metadata-only panel/report/monitor paths** (no packet-record decode):
  - Sessions API counts per-session records from binary metadata
    (`Archive.SessionSegmentStats`) and single-session legacy manifest counts;
    a legacy shared segment's per-session split is honestly unavailable
    (`evSession.PacketsKnown`/`DroppedKnown`, never `|| 0`). `sessionPacketCounts`
    (the JSON decoder) is gone.
  - `/records` preview is retired: it returns an explicit export-required notice
    (formats + export URL) after verifying the session from the index only, with
    no decode. `decodeRecords`/`evRecord` removed.
  - Report gathering (`internal/report/report.go`) and panel report session
    discovery (`internal/panel/report.go`) read per-session records/payload/time
    bounds from metadata and exact flow unions via `UnionFlows`; legacy figures
    are `unknown` (new `*Known` flags on CommandRow/MachineEvidence/EvidenceData/
    Totals/WorkerRow/SegmentRef) rendered as "unknown" by the template
    (`count`/`countBytes` helpers). Discovery is window+worker scoped (metadata
    carries no per-record run id). Report hash/provenance references unchanged.
  - Monitor `populateCommandPacketStats` uses all-time and whole-second windowed
    metadata queries; command totals and interval bins that the whole-second
    index cannot answer are `null`/unknown (`monCommand.Packets *int`,
    `IntervalPackets []*int`, `monInterval.PacketsKnown`), never coerced to 0.
    `archivedPackets` is metadata-only.
  - `Archive.scanSessions`/`readRecords` (NDJSON decoders) removed; no decoder is
    reachable from sessions/counts/sync/status/manifest/report/monitor/backup.
- **Spies**: `evidence.OnPacketRecordDecode` fires once per packet-record decode
  (binary and NDJSON) and is distinct from container header/footer/index reads
  and opaque hashing. Tests install a failing hook across the sessions/manifest/
  sync/records APIs, report gather and the Monitor overlay; export tests assert
  it DOES fire. New binary fixtures via `evidencestore/testfixture.SegmentRecords`.

### Frontend gate (step 6)

Backend done; then recorded `review-1.md` for the Evidence route/interaction and
the narrow Monitor unknown-bins behaviour, mapping each state to the implemented
API fields. The metadata-only sample `workflow/design/samples/T-0106-evidence-
metadata.html` already exists on `main` (supervisor's) and matches the final
behaviour; it is outside this task's `touches`, so it was neither edited nor
duplicated. **Stopped here for supervisor sample approval. No `EvidencePage.jsx`,
`MonitorPage.jsx`, `useMonitor.js`, `web/pages/evidence.html`, `web/assets/js/
live.js`, `web/assets/css/components.css` or `web/assets/dist/*` was modified.**

### Self-check

`go build ./...`, `go vet` on the changed packages, reproducible `scripts/build.sh
fleet-server`, and `scripts/test.sh server` + `scripts/test.sh agent` all pass.

### Scope and cleanup

Only `touches` files and free new files/tests/the task folder were changed; no
state/rules/generated/decisions/QUESTIONS or other-task files were touched. No
background process or temp dir remains (export scratch is removed on return;
`bin/fleet-server` is git-ignored build output). No merge/trial merge, push,
tag/release, deployment, production activation or real-data access occurred.

<!-- wf: commits=8c05251348519aa1cbd0da3dd43852e70ac27e24 left=- tests=server:pass,agent:pass blocked=no -->
