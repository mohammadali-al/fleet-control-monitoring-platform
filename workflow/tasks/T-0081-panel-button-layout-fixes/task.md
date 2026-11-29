---
id: T-0081
title: panel-button-layout-fixes
state: merged           # draft | ready | running | blocked | review | changes | merged | closed
touches: [web/src/pages/ProjectsPage.jsx, web/src/pages/MachinesPage.jsx, web/assets/css/components.css,
          web/assets/dist/app.js, web/assets/dist/app.css]
tests: [server]
after: []
shares: {}
model: {claude: "sonnet high"}
operator_check: "On Projects & Tests, a planned test's Start and Delete buttons sit side by side with a clear gap (not flush/overlapping). On Machines → Token-enrolled agents, each row's Stop and Detach buttons sit side by side with a clear gap and equal, aligned sizing (not wrapped onto two lines with uneven widths). No regression to the icon-btn menus or other button rows."
---

## Why

Two button rows in the React panel render with broken spacing (operator-reported, screenshots in this
task folder):

- **Projects & Tests** (`projects-tests-start-delete.png`): a planned test's **Start** and **Delete**
  buttons sit flush against each other with no gap — they read as crammed/overlapping.
- **Machines → Token-enrolled agents** (`agents-stop-detach.png`): each row's **Stop** and **Detach**
  buttons wrap onto two lines and sit at uneven widths (Stop narrower than the red Detach), instead of a
  clean side-by-side pair.

These are pure layout/CSS defects — the actions and handlers work.

## What to build

**Front-end only (React SPA, D-0011).**

1. **Projects test-row actions** — `web/src/pages/ProjectsPage.jsx` `<td className="actions">`
   (the planned-test branch, Start + Delete ~L762-785; and keep the Stop button in the running branch
   consistent). Give the two buttons a consistent horizontal gap so they never render flush.

2. **Token-enrolled agents row actions** — `web/src/pages/MachinesPage.jsx` Stop + Detach cell
   (~L2448-2467). The two buttons are separated only by a bare `{' '}` in a plain `<td>` with no flex
   layout, so they wrap and misalign. Lay them out as a non-wrapping side-by-side pair with a gap and
   consistent sizing.

3. Prefer fixing this at the **shared level** if it is one root cause: `.table .actions` in
   `web/assets/css/components.css:179` is `text-align: right; white-space: nowrap;` with **no gap
   between inline buttons**. A single reusable fix (e.g. an action-cell flex/gap rule) applied to both
   tables is preferred over two one-off patches — your call after checking what else uses `.actions` and
   adjacent button pairs, so you don't regress other rows.

4. Rebuild the bundle (`./web/build.sh`) and commit the updated `web/assets/dist/app.js` + `app.css`.

## Out of scope

- Any backend / handler / API change.
- Restyling buttons beyond spacing/alignment (no new colors, sizes, or variants unless strictly needed
  to align the pair).
- Other panel pages' layouts, unless a shared `.actions` fix naturally and safely improves them — verify
  no regression if so.

## Done means

- Projects & Tests: Start + Delete (and running-state Stop) sit side by side with a clear, consistent gap
  at desktop and narrow widths; never flush/overlapping.
- Token-enrolled agents: Stop + Detach sit side by side with a gap and equal, aligned sizing; no two-line
  wrap at normal widths.
- No visual regression to other `.actions` cells, the `icon-btn` row menus, or page-head action buttons.
- Bundle rebuilt; `gofmt`/`go vet`/`./scripts/test.sh server` green.

## Facts this brief relies on

- Projects Start/Delete buttons, no inter-button spacing: `web/src/pages/ProjectsPage.jsx:762-785`
  (inside `<td className="actions">`).
- Token-enrolled Stop/Detach buttons, separated only by `{' '}` in a plain `<td>`:
  `web/src/pages/MachinesPage.jsx:2448-2467`.
- Shared action-cell rule with no button gap: `web/assets/css/components.css:179`
  (`.table .actions { text-align: right; white-space: nowrap; }`).
- React SPA pages + bundle convention: see T-0066 / T-0047.

## Notes for the doer

- Screenshots in this folder: `projects-tests-start-delete.png` (Projects), `agents-stop-detach.png`
  (agents table). Treat them as the ground-truth bug report.
- Panel UI language is English (D-0003); Claude-only doer.
- Grep for every consumer of `.actions` and of adjacent `btn btn--sm` pairs before choosing a shared vs.
  local fix, and confirm no regression on the pages you don't touch directly.
