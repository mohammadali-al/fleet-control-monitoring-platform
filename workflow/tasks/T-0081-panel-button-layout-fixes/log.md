## 2026-11-29 — T-0081 panel-button-layout-fixes

- Audited all `.actions` table cells and adjacent `.btn--sm` pairs across `web/src/pages/`.
  - All existing `.row` and flex-wrapped containers already apply `gap: var(--sp-2)` / `var(--sp-1)`.
  - `BaselinePage.jsx`, `MachinesPage.jsx` (`2238`), `MonitorPage.jsx` (`2340`), `WatchdogPage.jsx`, `CommandsPage.jsx`, `EvidencePage.jsx`, and `ProjectsPage.jsx` (`1227`) use `.actions` with `icon-btn`s, single buttons, or an inner flex wrapper.
  - Only `ProjectsPage.jsx` Planned & Running Tests (`Start` + `Delete`) and `MachinesPage.jsx` Token-enrolled agents (`Stop` + `Detach`) lacked inter-button spacing/non-wrapping pair layout.
- Updated `web/assets/css/components.css`:
  - Added `.table .actions > * + * { margin-left: var(--sp-1); }` and `.table .actions > .btn + .btn { margin-left: var(--sp-2); }` so adjacent table action controls/icon buttons never render flush without altering `td` table-cell layout or `.menu` popups.
  - Added `.table .actions__pair` (`display: inline-grid; grid-auto-flow: column; grid-auto-columns: 1fr; gap: var(--sp-2); vertical-align: middle;`) for non-wrapping, equal-width, side-by-side button pairs.
- Updated `web/src/pages/ProjectsPage.jsx`: wrapped the Planned & Running Tests `<td className="actions">` button branches (`Start`+`Delete` and running `Stop`) in `<div className="actions__pair">`.
- Updated `web/src/pages/MachinesPage.jsx`: changed the Token-enrolled agents action cell from bare `<td>` + `{' '}` to `<td className="actions"><div className="actions__pair">` wrapping `Stop` and `Detach`.
- Rebuilt web bundle via `bash web/build.sh` (`assets/dist/app.js` 612.0kb, `assets/dist/app.css` 40.6kb).
- Verification: `gofmt -l .` (clean), `go vet ./...` (pass), `go build ./...` (pass), `bash scripts/test.sh server` (all packages pass).

<!-- wf: commits=6133f80 left=- tests=server:pass blocked=no -->
