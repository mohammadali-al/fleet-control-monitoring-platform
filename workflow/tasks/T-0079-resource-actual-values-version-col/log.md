# T-0079 Log

- Added `formatLoadPerCPU` and `fmtMemUsage` helpers in `web/src/pages/MachinesPage.jsx` and updated `ResourceCell` and `DetailResourceSection` (receiving `machine.specs?.mem_bytes`) to display actual values alongside percentages: CPU with `load <load_per_cpu>` and memory with `<used> / <total>` via `fmtBytes` (falling back to `%`-only when `specs.mem_bytes` is absent). Also added a `Memory` used/total row in `DetailResourceSection`'s `<dl>`.
- Added `.table .col-tight { width: 1%; white-space: nowrap; }` in `web/assets/css/components.css` and applied it to the `Version` column `<th>` and `<td>` in `web/src/pages/MachinesPage.jsx` so the column shrinks to its content without clipping.
- Rebuilt SPA bundle (`./web/build.sh` -> `web/assets/dist/app.js`, `web/assets/dist/app.css`).
- Verified `go build ./...` and `./scripts/test.sh server` pass. (`check-app` not present in workspace/PATH.)

<!-- wf: commits=5991c0f left=- tests=server:pass blocked=no -->
