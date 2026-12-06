# T-0114 log

## Doer entry
Moved the live-chart scroll indicator to the plot top: JSX inline style `bottom` -> `top: ${area.top}px` (left/right and guard kept); CSS `.mchart-scroll` fallback `bottom: 26px` -> `top: 8px`. Rebuilt app.js + app.css. build.sh OK, test.sh server pass. No headless/check-app harness used.

<!-- wf: commits=PENDING left=- tests=server:pass blocked=no -->
