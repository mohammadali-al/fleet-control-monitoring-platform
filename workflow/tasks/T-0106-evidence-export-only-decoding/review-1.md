# T-0106 review-1: Evidence / Monitor metadata-only UI sample

Status: **awaiting supervisor sample approval**. Backend (steps 1–5) is complete,
builds, and both test groups pass. No frontend code or bundles were touched
(the two-phase gate). This note records the proposed route/interaction so the
supervisor can approve before any `EvidencePage.jsx` / `MonitorPage.jsx` /
`useMonitor.js` / `web/assets/dist/*` change.

## Sample used

`workflow/design/samples/T-0106-evidence-metadata.html` already exists on `main`
(supervisor's review commit "Review evidence contracts … metadata-only UI
sample"). It is **outside this task's `touches`**, so I did not edit or duplicate
it. I verified it already matches the behaviour the backend now produces; the
mapping below is the review record. **Decision for the supervisor:** approve this
existing sample as the T-0106 sample, or ask for a separate copy under the task
folder.

Open it from a browser (static fixtures, no network). It reuses the real
`web/assets/css/*` tokens/components, so it is the existing Evidence markup, not
a redesign. No terminal/hacker-skin or unrelated-tab changes are proposed.

## Proposed Evidence route / interaction

Route unchanged: the SPA `Evidence` page (`/evidence`), tabs **Sessions / Sync
(pull) / Export**. Normal navigation and polling must call only metadata APIs —
never `/records` for packet bytes.

Sessions list (`GET /api/evidence/sessions`), one row per session:

| Sample row | Meaning | API fields (implemented) |
|---|---|---|
| `session-indexed` — Packets `1,224`, Dropped `0`, chip **Synced** | binary metadata, exact | `packets_known:true`, `packets`, `dropped_known:true`, `shared` |
| `session-legacy` — Command/Packets **Unavailable**, Dropped **Unknown**, chip **Legacy evidence** | legacy object / legacy shared segment: per-session split not in metadata | `packets_known:false` (show "unavailable", never 0), `dropped_known:false` |
| `session-empty` — Packets `0`, chip **Session metadata only** | zero-packet session with durable metadata | `packets_known:true`, `packets:0` |

Rules the page must honour (all backed by the new fields):
- Render `packets` only when `packets_known` is true; otherwise show
  "unavailable"/"unknown" (the sample's wording). Never `|| 0`.
- A `shared:true` session whose legacy split is unknown shows unavailable; a
  shared session from a `.fev` container shows the exact per-session count.
- Dropped follows `dropped_known` the same way.

Session detail panel: metadata only. Explicit note (sample):
"Packet details are available through export. Opening this session does not load
packets." The only packet action is **Export this session**.

Export-required packet detail: `GET /api/evidence/sessions/{m}/{s}/records` no
longer returns records; it returns, with **no decode**:
`{ export_required:true, segments, membership_known, formats:["pcapng","csv","json"], export:"<url>", detail:"…" }`
(404 for an unknown session). The page shows the export-required notice and the
export action instead of a packet table. `membership_known:false` is where a
legacy segment of unknown membership is included as an export candidate.

Export tab / action: `GET /api/evidence/export?format=&machine=&session=&from=&to=`
streams pcapng/CSV/JSON. Sample copy states payload-prefix retention and that
trimmed bytes are not reconstructed — matches the exporter.

Manifest (`GET /api/evidence/manifest/{m}`): each segment carries
`records_known` (false for a byte-preserved legacy object), so the record count
renders as "unknown" rather than 0.

## Narrow Monitor unknown-bins behaviour

Only the command packet overlay changes; the chart encoding and other Monitor
interactions are unchanged. `GET /api/monitor/live` command/interval fields:
- `commands[].packets` is `null` when the exact total is unavailable (legacy, or
  legacy shared segment); otherwise the exact total from binary metadata.
- `commands[].interval_packets` is an array where a **null element** is an
  interval the whole-second metadata index cannot answer (e.g. a sub-second
  window boundary). Never a coerced 0.
- `intervals[].packets_known` is false when any contributing bin was unknown, so
  the overlay total is not presented as exact.

Sample section "Monitor packet overlay: unavailable interval" shows exactly this:
"Packets in interval: unavailable … Session total: 1,224 packets. Selected
interval: unavailable." The MonitorPage must keep unknown bins (no `|| 0`,
`MonitorPage.jsx:540`).

## After approval (phase 2, not done here)

`EvidencePage.jsx`: stop requesting `/records` on navigation/polling; render the
export-required notice; show `packets_known`/`dropped_known`/`records_known`
honestly; keep manual pull, sync status and machine/session filters.
`MonitorPage.jsx` + `useMonitor.js`: carry null bins/totals through unchanged
otherwise. Then rebuild `web/assets/dist/app.js` / `app.css` and run
check-app/browser smoke (report if that path is unavailable in the environment).

**Stopped here for sample approval; no JSX or bundle was modified.**
