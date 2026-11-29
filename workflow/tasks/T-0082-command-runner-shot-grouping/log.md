## 2026-11-29 — T-0082 command-runner-shot-grouping (Build phase)

- Implemented the approved frontend-only shot-grouping design from `review-1.md` without modifying any backend Go files.
- Added `web/src/hooks/useCommandShots.js`:
  - `groupSessionsIntoShots(commands, sessionShotMap)` clusters sessions by identical `command` (and `user` when present), explicit `sessionShotMap` keys or 1500 ms `queued_at` window, and distinct `machine` IDs.
  - Added `exitSummary`, `summarizeShotStateCounts`, `summarizeShotDuration`, `summarizeShotResults`, `summarizeShotMachines`, and `shotMatchesFilter`.
- Updated `web/src/pages/CommandsPage.jsx`:
  - Moved `History` out of `col-8 stack` into a full-width `col-12` band below `New run` (`col-4`) and `Live runs` (`col-8`).
  - Rendered active-only `.shot` groups in `Live runs` with per-shot summary chips and `Terminate all` (parallel `POST /api/commands/:session/cancel` for active sessions), pruning finished shots from `runs` and clearing completed stream decoders once confirmed in history.
  - Preserved `queued_at` and `user` across `/ws/events`, `/api/commands?mode=oneshot`, and `submitCommand`, and tracked submit-time `sessionShotMapRef`.
  - Rendered grouped one-row-per-shot `History` with expandable `.shot-subrow` per-agent details, shot-level filter matching (command, sessions, machines, formatted exit labels), and `Send to New run` pre-filling command + available online agents with a warning banner for skipped unavailable agents.
- Updated `web/assets/css/components.css`: added `.shot*` and `.shot-subrow` styles using existing CSS variables only.
- Rebuilt web bundle via `bash web/build.sh` (`assets/dist/app.js` 618.7kb, `assets/dist/app.css` 42.9kb).
- Verification: `gofmt -l .` (clean), `go vet ./...` (pass), `go build ./...` (pass), `bash scripts/test.sh server` (all packages pass).

<!-- wf: commits=85b0007 left=- tests=server:pass blocked=no -->
