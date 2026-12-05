---
id: T-0106
title: evidence-export-only-decoding
state: merged
touches: [internal/evidence/export.go, internal/evidence/archive.go, internal/panel/evidence.go, internal/panel/report.go, internal/panel/monitor.go, internal/report/report.go, internal/report/html.go, internal/report/template.gohtml, internal/fleet/observe.go, web/src/pages/EvidencePage.jsx, web/src/pages/MonitorPage.jsx, web/src/hooks/useMonitor.js, web/pages/evidence.html, web/assets/js/live.js, web/assets/css/components.css, web/assets/dist/app.js, web/assets/dist/app.css]
tests: [server, agent]
after: [T-0105]
shares: {}
model: {claude: "opus high"}
operator_check: "Evidence browsing and ordinary reports use only binary metadata; there is no automatic packet preview. Explicit PCAPNG/CSV/JSON export streams correct packet/session/command data without leaving a decoded cache; legacy missing metadata is visibly unknown."
---

## Why
Today the Evidence page and reports parse packet files on normal reads. The operator requires
packet evidence to remain binary at rest, with packet decompression/deserialization only on
explicit export. Preserve useful metadata browsing and T-0102 command-aware exports without
hidden decoding. Contract: `workflow/design/binary-evidence-storage.md`.

## What to build
### Backend

1. Make one streaming export reader for new containers and legacy NDJSON. Dispatch by validated
   magic/schema/codec, never extension alone. Preserve filters, exact record order/precision,
   full/trimmed payload status, all identifiers and unknown fields where the selected export can
   represent them. Export does not claim reconstruction of trimmed bytes. Validate hashes and
   enforce decompression/record bounds; corrupt/unsupported input fails explicitly, not as success.
2. PCAPNG, CSV and JSON are user-selected outputs streamed directly to the response/file. Carry
   archived command/session metadata from T-0102; document schema/column additions and PCAPNG
   metadata. Cancellation stops work promptly; bounded memory and no packet-body JSON cache,
   decoded temp archive, background export or automatic persistent JSON mirror.
3. Remove packet reads from sessions/counts/sync/status/manifest APIs, report session discovery
   (`internal/panel/report.go`) and normal report gathering.
   Use T-0103/105 binary metadata, exact flow-set union across segments/sessions, counts and time
   bounds. Define behavior for narrower-than-index time filters. Missing legacy summaries or
   unsupported precision are explicit unavailable/unknown values with explanations, never zero
   or an invented exact count. Keep report hash/provenance references meaningful.
   Include Monitor's `populateCommandPacketStats`: replace packet reads for command totals and
   interval overlays with supported index queries. Preserve unknown bins through MonitorPage;
   do not coerce missing metadata with `|| 0` or label incomplete totals exact.
4. The existing `/records` packet-preview endpoint must not trigger decoding on ordinary use.
   Retire or return an explicit export-required response and update all callers. No decoder or
   packet-block reader is reachable from polling, reports, list/search, backup or restore. Read-only
   legacy metadata can still be displayed; only explicit conversion builds missing summaries.
5. Add instrumentation/spies that fail packet-block decoding/decompression during metadata/report
   tests. Container header/footer/index reads and opaque-byte integrity hashing remain allowed;
   distinguish them from opening a packet-record decoder in the assertions.
   Explicit export tests cover new+legacy/mixed archives, empty/full/trimmed payloads, machine/
   session/time filters, unknown enums/fields, malformed lengths, corrupted frames/hashes, future
   major, disconnected clients, command attribution and PCAPNG payload/capture-length semantics.
   An explicit session export must consider legacy segments with unknown membership before
   decoding/filtering, or explicitly refuse with conversion-required/incomplete status; the current
   indexed-session prefilter must not silently omit matching legacy packets. Add that regression.
   Packet-access spies must also cover live/history Monitor requests and command overlays.

### Frontend

6. First create this task's sample from existing Evidence markup, showing metadata-only sessions,
   unknown/partial evidence, available export actions and export-required packet detail. Record
   its proposed route/interaction in `review-1.md`; obtain supervisor/sample approval before UI
   coding. No redesign of unrelated Evidence tabs or terminal/hacker skin.
7. Update EvidencePage so normal navigation/polling never requests `/records`. Preserve manual
   pull, sync status, machine/session filters and explicit export choices. Show command/session
   metadata from binary indexes and make unavailable legacy stats honest. Rebuild bundles and
   run the repository's check-app/browser smoke path; if missing, report that limitation explicitly.
   Include a narrow sample/check for Monitor's unknown packet totals/bins; keep its chart encoding
   and other interactions unchanged.

## Out of scope
No capture semantics changes, retention/prune, automatic transcoding, old-file conversion, new
packet-search indexing service, production data or release activation. Metadata parsing is allowed;
calling ordinary viewing a hidden export to bypass the operator's requirement is not.

## Done means
- Metadata-only APIs/reports/page navigation cause zero packet-record decoding/decompression; UI samples
  match final behavior. Legacy unknown/incomplete evidence is visible, not silently counted zero.
- Explicit exports decode both formats correctly and preserve command/session/hash/payload
  semantics, with no decoded evidence file left on worker/server after completion/cancellation.
- Server/agent groups, metadata/export regression tests, UI build/check and reproducible Go build
  pass; whole-suite trial merge remains the supervisor's gate.

## Facts this brief relies on
- Session counting scans JSON records: `internal/panel/evidence.go:165`.
- Packet preview decodes JSON via export: `internal/panel/evidence.go:258`.
- Export rejects non-none compression: `internal/evidence/export.go:106`.
- Report currently scans records to count packets/flows: `internal/report/report.go:485`,
  `internal/report/report.go:542`.
- Panel report session discovery independently scans packets: `internal/panel/report.go:415`;
  report templates render numeric counts directly: `internal/report/template.gohtml:55`.
- Evidence UI requests per-session records: `web/src/pages/EvidencePage.jsx:291`.
- Monitor packet counters scan segments: `internal/panel/monitor.go:501`;
  its UI coerces missing interval counts to zero: `web/src/pages/MonitorPage.jsx:540`.
- Archive currently scans sessions at commit: `internal/evidence/archive.go:220`; T-0104 removes it
  for the binary path, so re-audit this after that dependency rather than reintroducing it.

## Notes for the doer
Read AGENTS.md, enforced rules, shared binary design and predecessor specs. All sources/archives
are synthetic fixtures. Stop on hook refusal. Touches includes existing backend/UI consumers;
new sample/tests are free. If another existing consumer reads packet files, report missing touches
before editing it. Append log + wf footer; supervisor owns sample review, state and trial merge.

- 2026-12-05 supervisor re-audit (predecessors now MERGED into `main`): T-0102, T-0103,
  T-0104 and T-0105 are merged — base this task on **current `main`**, not on a stacked
  `task/T-0105` branch. All binary metadata (`internal/evidenceformat`,
  `internal/evidencestore`), T-0102 session/command carry, and the opaque store are available
  on `main`. Fact anchors re-verified against `main`; symbols are correct with minor line drift
  (`internal/panel/evidence.go` ~165/258, `internal/report/report.go` ~487/544,
  `internal/panel/monitor.go` :501 exact, `web/src/pages/MonitorPage.jsx` :540 exact,
  `web/src/pages/EvidencePage.jsx` :291 exact). **`internal/evidence/archive.go:220` is now `Commit`** —
  T-0104 already removed the session-scan-at-commit for the binary path, so do NOT reintroduce a
  packet scan there; use the binary metadata index as the brief requires.
- **Two-phase frontend gate**: do the full backend (steps 1–5) and then step 6 (create the
  Evidence sample from existing markup + record the proposed route/interaction in `review-1.md`),
  then **STOP and hand back for supervisor sample approval**. Do NOT edit `EvidencePage.jsx` /
  `MonitorPage.jsx` / `useMonitor.js` or rebuild `web/assets/dist/*` until that approval.
