---
id: T-0082
title: command-runner-shot-grouping
state: merged           # draft | ready | running | blocked | review | changes | merged | closed
touches: [web/src/pages/CommandsPage.jsx, web/src/hooks/, web/assets/css/components.css,
          web/assets/dist/app.js, web/assets/dist/app.css,
          internal/panel/api.go, internal/panel/command.go]
tests: [server]
after: []
shares: {}
model: {claude: "sonnet high"}
operator_check: "On Command Runner (Mode A): History is a full-width band BELOW New Run + Live Runs. Live Runs shows only ACTIVE shots (nothing finished), with each shot (one submit = one command on N agents) as its own clearly separated group containing that shot's per-agent cards, plus a 'Terminate all' for the shot. A finished shot leaves Live Runs and appears in History as ONE row per shot: Command/Queued are single values, while Session/Machine/Duration/Result show the per-agent values; each History row has a 'Send to New run' button that loads that shot's command + agent selection into the New Run form (does not run it)."
---

## Why

The one-shot Command Runner (`web/src/pages/CommandsPage.jsx`) models every (agent, session) as an
independent record — `runs` (`:262`) and `history` (`:263`) are per-agent, `activeRuns` just filters
history by state (`:556`). But the operator's unit is the **shot**: one submit = one command run on N
selected agents at once, producing N sessions. Because nothing groups those N sessions, the UI is wrong
in several ways the operator flagged (screenshots in this task folder):
- History sits in the right column under Live Runs; it should be a full-width band at the bottom.
- Live Runs interleaves cards from different shots, and keeps showing finished shots even though History
  already has them.
- A 3-agent shot produces 3 History rows for what is one logical run.
- No way to re-load a past shot (command + its agents) into the form; no shot-level "terminate all".

## What to build

This is a **needs brief**, not a design. The exact layout/markup is the doer's to design (see Notes).
The required behavior:

1. **Shot as the grouping unit.** Introduce a shot/batch concept: one submit → one shot → N agent
   sessions. Decide in the design phase whether to **derive** the grouping on the front end (same command
   + same queued timestamp + agent set — the per-agent records already share a QUEUED time) or **persist
   a `batch_id`/`run_id`** emitted at submit on the backend. Prefer the smallest change that is **consistent
   with the current per-session data handling** (operator's explicit requirement) — do not break existing
   `/api/commands?mode=oneshot` consumers or the live `/ws/events` oneshot updates.
2. **History moves to a full-width band below** New Run + Live Runs (today New run is `col-4`, Live view +
   History share `col-8` at `:743`; History comes out of that column to the page bottom).
3. **Live Runs = active shots only.** Once all of a shot's agents reach a terminal state, the whole shot
   leaves Live Runs (it is now in History). Active shots are shown as **separate groups**, one per shot
   (header = command + submit time), each containing that shot's per-agent cards — never interleaved.
4. **Terminate all (per shot).** Each active shot group gets a "Terminate all" that terminates that shot's
   still-running agents (reusing the existing per-session terminate/cancel at `:194-198`). Per-card
   terminate stays.
5. **History = one row per shot.** Collapse the N per-agent rows into one:
   - **Common/fixed columns, single value:** Command, Queued.
   - **Per-agent columns, multi-value:** Session, Machine, Duration, Result — shown compactly within the
     one row (e.g. a summary like "3 agents · 2 Exited 0, 1 Terminated" that expands to per-agent lines).
   - Keep the filter working across the grouped rows (today `:560`).
6. **"Send to New run" per History row.** A button that loads that shot's **command + the agents it used**
   into the New Run form (selects those agents, fills the command/timeout) — it **pre-fills, does not run**.
   This is distinct from the existing immediate per-session **Re-run** (`:857`); decide in the design
   whether Re-run stays, moves, or is replaced at the shot level.

## Out of scope

- Mode B interactive shell (that's a separate page/flow).
- Changing capture/evidence behavior or the command-execution semantics themselves.
- Any new backend beyond what grouping strictly needs (a `batch_id` at most) — no schema churn, no new
  stores.

## Done means

- All six behaviors above hold; `operator_check` passes end to end.
- No regression to one-shot submit, the live-streamed cards, per-card terminate, or the history filter.
- Grouping is consistent with existing data (no duplicate/lost sessions; a shot with 1 agent still works).
- Bundle rebuilt (`web/build.sh`); `gofmt`/`go vet`/`go build`/`scripts/test.sh server` green (plus any
  new backend tests if a `batch_id` path is added).

## Facts this brief relies on

- Page + layout grid, New run `col-4`, Live view + History in `col-8 stack`: `web/src/pages/CommandsPage.jsx:602`, `:604`, `:743`, `:783`.
- Per-agent data model (`runs` shape, `history`, `activeRuns` filter): `:262`, `:263`, `:556`; no shot/batch id exists.
- Live cards + per-card Terminate/Cancel: `:194-198`.
- History rows + Re-run button + filter: `:829-857`, `:560`.
- Oneshot source API: `GET /api/commands?mode=oneshot` (`:289`); live updates via `/ws/events` oneshot (`:402`).
- React SPA contract + bundle rebuild: T-0047; panel UI language English (D-0003).

## Notes for the doer

- **Design-first (two-phase).** This is a UX redesign, so do NOT jump to code: first produce a short
  **design** (layout of the new full-width History band + shot-grouped Live Runs + the grouped-History row
  with its multi-value cells and the "Send to New run" button, and your chosen grouping approach — derived
  vs. persisted `batch_id`, with the trade-off). Write it to `review-1.md` in this task folder and **STOP**
  for supervisor review. Only code after approval.
- Use the UI reference repo `https://github.com/nextlevelbuilder/ui-ux-pro-max-skill` for the visual
  design (doer uses it, not the supervisor).
- Screenshots in this folder are the operator's ground-truth report of the current problems.
- Keep the terminal/hacker panel skin consistent with the rest of the panel.
