# T-0110 log

## Doer entry
- SPA (web/src/pages/CommandsPage.jsx): removed the finished-shot prune in refreshHistory (and its now-unused finishedInHistory set). The Live Runs panel now renders every shot in `runs` (active and finished), so a finished card flips to its terminal state (existing RunCard/exitSummary/fmtDur: Exited N / Terminated + duration) and keeps its output. Finished shots show an outline state chip and no "Terminate all" button; header reads "N finished shot(s)" / "Idle" when nothing is active; empty-state copy updated.
- submitCommand now sweeps finished shots (all sessions finished, kept/swept as a unit via groupSessionsIntoShots) before adding the new cards; queued/running shots are kept, so a shot launched during a running one shows both. Dedup-by-session and newest-first unchanged. Swept sessions stay in knownSessionsRef/sessionShotMapRef (unique session ids; History grouping keeps its explicit shot key) and are recorded in a new sweptSessionsRef so a stale history refresh cannot re-add a swept card.
- Legacy (web/assets/js/live.js, web/pages/commands.html): the legacy page never removed cards at all; live.js:535 only computed the header chip count from history. Added a per-card shot id (client-shot-N per submit, solo:<session> otherwise), sweepFinished() on a successful submit (finished shots only; running/queued kept) and a swept map guarding stale refreshes. Finished cards persist until the next submit. commands.html empty-state copy updated. Parity with SPA, no divergence.
- No timers, no per-card dismiss, no "Clear finished" control. No CSS change (app.css unchanged; an unstyled `shot--finished` class hook was added on the shot section). No backend/API/websocket change.
- Rebuilt web/assets/dist/app.js via web/build.sh (643.8kb; app.css unchanged); removed the web/node_modules the build installed.
- Validation: go build ./... pass; scripts/test.sh server pass (internal/panel bundle-embed tests pass, no test strings needed changing); node --check live.js ok. No check-app/headless-browser harness exists, so no UI check ran.

<!-- wf: commits=ad071da left=- tests=server:pass blocked=no -->
