---
id: T-0079
title: resource-actual-values-version-col
state: merged
touches: [web/src/pages/MachinesPage.jsx, web/assets/css/components.css, web/assets/dist/, web/dist/index.html]
tests: [server]
after: [T-0078]
shares: {}
model: {claude: "sonnet high"}
operator_check: "On the Machines page, the Resources meters now show the ACTUAL value next to each percentage — memory as used/total (e.g. '42% · 1.3 / 3.8 GB') and CPU with its load (e.g. '7% · load 0.14') — in both the table cell and the details drawer. The VERSION column is no longer over-wide; it shrinks to its content so the table reads tighter. No telemetry/behavior changes."
---

## Why

Two operator-requested Machines-page tweaks after T-0078:
1. The Resources meters show only percentages (`CPU 0%`, `MEM 4%`); the operator wants the **actual values**
   shown too (memory in GB/MB, CPU's load), alongside the percentages.
2. The **VERSION** column is too wide — it takes far more horizontal space than its content (`0.7.0`) needs,
   leaving a large gap before the next column. Narrow it to fit its content.

Both are **frontend-only**: the absolute memory total is already available as `machine.specs.mem_bytes`,
and the live `mem_percent` gives usage — so used memory is `mem_percent/100 × specs.mem_bytes`, no telemetry
change needed. CPU's load is already in the payload (`resource.load_per_cpu`).

## What to build — FRONTEND only

1. **Actual values in the Resources meters** (`ResourceMeter` / `ResourceCell` `web/src/pages/MachinesPage.jsx:195,224`,
   and `DetailResourceSection` `:265`):
   - **Memory:** next to `{pct}%`, show **used / total** using `fmtBytes` (already imported, `:8`):
     `total = machine.specs?.mem_bytes`, `used = Math.round(pct/100 * total)`. Render e.g. `42% · 1.3 / 3.8 GB`.
     When `specs.mem_bytes` is missing, fall back to showing just the `%` (current behavior).
   - **CPU:** next to `{pct}%`, show the load, e.g. `7% · load 0.14` from `resource.load_per_cpu`
     (already computed as `load` in `ResourceCell`, `:231`). (CPU has no byte value; load is its actual reading.)
   - Keep the compact row cell readable — put the actual value as a small secondary bit in `meter__text`
     (or a tight sub-line), not a second full-width block; it may widen the cell modestly, that's fine.
     In the drawer (`DetailResourceSection`) there's more room — show it inline with the meter and/or in the
     existing `<dl>` (it already lists Load/CPU and Egress; add used/total memory there too).
   - The tooltip/aria can keep their current text (or include the actual values); don't regress a11y.

2. **Narrow the VERSION column** (the machines table, header `VERSION`, cell renders `<VersionCell>`
   `:2143`). The column stretches because the auto-layout table gives it slack. Constrain it to its content —
   e.g. a `width: 1%; white-space: nowrap` on the VERSION `<th>`/`<td>` (the standard shrink-to-fit trick),
   or a small `max-width` — so it hugs `0.7.0` (+ the optional `Outdated` chip / update sub-line, which should
   still fit/wrap acceptably). Don't shrink any other column or clip content.

3. **Rebuild + commit the SPA bundle** (`./web/build.sh` → `web/assets/dist/app.{js,css}`, `web/dist/index.html`).

## Out of scope

- No backend/telemetry change (no new payload fields) — memory total comes from existing `specs.mem_bytes`.
- No change to the resource thresholds/colors, the Disk column, or any other page.
- Don't restructure the table or the drawer beyond the two tweaks above.

## Done means

- Each Resources meter (row cell + drawer) shows the actual value beside the `%`: memory as used/total, CPU
  with load; falls back to `%`-only when `specs.mem_bytes` is absent; `Unreported` unchanged when no resource.
- The VERSION column fits its content (no large empty gap) without clipping or wrapping `0.7.0`; other columns
  unaffected.
- `go build ./...` ok, `scripts/test.sh server` passes (unaffected), `check-app` clean on the Machines page in
  light + dark (if available); bundle rebuilt + committed.

## Facts this brief relies on

- Resources widget: `web/src/pages/MachinesPage.jsx` — `ResourceMeter` `:195`, `ResourceCell` `:224`
  (has `cpu`, `mem`, `load` already), `DetailResourceSection` `:265`. `fmtBytes` imported at `:8`; used for
  disk at `:168` and specs RAM at `:1006` (`machine.specs.mem_bytes`). Payload fields on `machine.resource`:
  `cpu_percent`, `mem_percent`, `load_per_cpu`, `egress_mbps`, `at`.
- VERSION column: `VersionCell` `:374`, rendered in the row at `:2143`; table uses auto layout
  (`style={{ width: 'auto' }}` `:2035`).
- Committed bundle: `web/assets/dist/app.{js,css}`, `web/dist/index.html` (`web/build.sh`).

## Notes for the doer

- Run `./scripts/wf start T-0079` before committing; commit only inside `touches` + append `log.md` with the
  `wf:` footer. Do NOT push/merge/branch-delete, edit `state:`, or touch decisions/generated/other tasks. A
  hook refusal means STOP and report.
- Operator-specified tweak, implement directly (no design-review handback). Keep the diff tight. UI language
  English (D-0003).
