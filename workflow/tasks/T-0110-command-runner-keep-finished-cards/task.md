---
id: T-0110
title: command-runner-keep-finished-cards
state: merged            # draft | ready | running | blocked | review | changes | merged | closed
touches: [web/src/pages/CommandsPage.jsx, web/assets/js/live.js, web/pages/commands.html, web/assets/css/components.css, web/assets/dist/app.js, web/assets/dist/app.css]
tests: [server]
after: []
shares: {}
model: {claude: "sonnet high"}
operator_check: "In Command Runner > Live Runs, a command that exits instantly (e.g. `ls`) no longer flashes and vanishes: its card stays, showing the terminal state (Exited N / Terminated · duration) with its output still readable. The card is removed only when you submit the NEXT shot, and even then only finished/terminated cards are swept — any shot still running is kept, so launching a new shot while another is running shows both. Nothing auto-dismisses on a timer."
---

## Why
In Command Runner (Mode A) the **Live Runs** panel removes a shot's cards as soon as the shot
finishes ("Submitted commands appear here … and leave once finished"). For a command that exits
almost immediately (`ls`, `true`, a typo), the card appears and disappears before the operator can
read the exit status or output — it looks like nothing happened. The operator wants finished cards
to **persist** so fast commands stay readable, cleared only when the next shot is submitted, and
never on a timer. Running shots must never be swept, so a new shot launched while another is still
running shows both.

## What to build

**Frontend only. No backend, no API, no protocol change.** Terminal-state rendering already exists
(`exitSummary` → `Exited 0` / `Exited N` / `Terminated` with tone + icon, `useCommandShots.js:14`);
this task changes only the **card lifecycle** (when cards leave the Live Runs list).

New lifecycle rule (both the SPA page and the legacy page):
1. **Keep finished/terminated cards.** A shot's cards are NOT removed when the shot finishes. The
   card flips to its terminal state (`Exited N` / `Terminated`, with duration where available — the
   existing `exitSummary` / duration helpers) and keeps its streamed output visible.
2. **Sweep only on the next submit, and only finished ones.** When a new shot is submitted, remove
   the cards of shots that are **finished/terminated**, then add the new shot's cards. Cards of
   shots still **queued/running are kept** — so submitting a new shot while an earlier one is still
   running shows both shots' cards.
3. **No auto-dismiss / no timer.** Do not add any time-based removal. Do not add per-card dismiss
   buttons or a "Clear finished" control (out of scope — the next-submit sweep is the only removal).
4. "Latest run" = latest **shot** (a shot may target several agents → several cards; that is one
   shot and is kept/swept as a unit). Grouping/ordering (newest-first) is unchanged.

SPA (`web/src/pages/CommandsPage.jsx`):
- Remove the finished-shot pruning that currently fires on history refresh
  (`CommandsPage.jsx:411-421`, "Prune finished shots whose sessions are all confirmed finished in
  history") so a finished shot is no longer auto-removed from `runs`. (History/`refreshHistory`
  itself, and the History view, stay as they are — this only stops the live-panel prune.)
- In `submitCommand` (`:561`), before adding the new cards to `runs` (`:609-619`), drop the
  finished/terminated cards from `runs` and keep queued/running ones. Keep the existing dedup by
  `session` and newest-first ordering; keep `knownSessionsRef` / `sessionShotMapRef` consistent
  (don't leave a swept session marked known, or re-add a card that was swept).
- The `Idle` / running header indicator and the empty-state copy stay accurate (empty only when no
  cards remain; "leave once finished" wording in the empty-state hint should be updated to match
  the new behaviour).

Legacy page (`web/assets/js/live.js`, served at `/commands.html`):
- Apply the same rule where the page currently drops finished cards
  (`live.js:535`, `list.filter(c => c.state !== 'finished')`): keep finished cards, sweep
  finished-only on new submit, keep running. If the legacy page's structure makes exact parity
  impractical, report it rather than diverging silently.
- `web/pages/commands.html` / `components.css`: change only if needed to render a persisted
  terminal card (the terminal tones/icons already exist; likely little or no change). No redesign,
  no new controls, no terminal/hacker-skin changes.

Then **rebuild the bundles** `web/assets/dist/app.js` (and `app.css` only if CSS changed) via the
repo's web build path.

## Out of scope
- Any backend/API/websocket change; command execution, queueing, timeouts, confirmation gate.
- Persisting run output to disk / a run-output history feature (History already exists and is
  unchanged; this task does not add stored transcripts).
- Per-card dismiss (×), a "Clear finished" button, max-N retention, or any timer-based dismissal.
- Monitor, Evidence, Terminal (Mode B), or any other page. No restyle beyond what a persisted
  finished card strictly needs.

## Done means
- A fast command (`ls`) leaves its card visible in Live Runs after it exits, showing the terminal
  state (Exited N / Terminated · duration) with output still readable; it is not removed on a timer.
- Submitting the next shot removes finished/terminated cards and keeps any still-running shot's
  cards (a new shot during a running shot shows both).
- SPA and legacy `/commands.html` behave the same; empty-state/"leave once finished" copy updated.
- Bundles rebuilt; the bundle-embed server test still passes; `go build ./...` reproducible.
  `scripts/test.sh server` passes. No real data; frontend-only.

## Facts this brief relies on
- Live-panel prune of finished shots (remove this): `web/src/pages/CommandsPage.jsx:411-421`
  ("Prune finished shots whose sessions are all confirmed finished in history").
- Submit handler that adds new cards to `runs`: `web/src/pages/CommandsPage.jsx:561`
  (`submitCommand`), additions at `:609-619` (`setRuns`, dedup by `session`, newest-first).
- Live runs state + history: `web/src/pages/CommandsPage.jsx:320-325` (`runs`/`history` state),
  `:352` (`refreshHistory`).
- Terminal-state rendering already present: `web/src/hooks/useCommandShots.js:14` (`exitSummary`
  → `Exited 0`/`Exited N`/`Terminated`, tone + icon), duration helpers `:187`.
- Legacy page drops finished cards here: `web/assets/js/live.js:535`
  (`list.filter(function (c) { return c.state !== 'finished'; })`); card state set finished at
  `live.js:612`.
- Legacy markup / page: `web/pages/commands.html`. Bundles: `web/assets/dist/app.js`, `app.css`.

## Notes for the doer
- Read AGENTS.md and `workflow/rules/enforced.md` first. Frontend-only; stay within `touches`
  (new test files are free). Stop on hook refusal.
- This is a **card-lifecycle** change only — do not touch command execution, the API, or the
  websocket event handling beyond what sets a card's state.
- Keep `knownSessionsRef` and `sessionShotMapRef` consistent when sweeping finished cards, so a
  swept session is not wrongly treated as still-known and a later identical session id (if any) is
  not dropped.
- There is no headless-browser/check-app harness in this repo; the available guard is the Go
  server test that embeds and serves the bundle plus the esbuild build. Rebuild the bundle and run
  `scripts/test.sh server`. If you change user-visible strings the bundle test asserts, update the
  test (it is in `touches`-free test territory — report which test).
- Keep SPA and legacy page in parity; if full parity on the legacy page is impractical, report it.
