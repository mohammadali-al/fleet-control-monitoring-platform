# T-0082 Design: Command Runner Shot Grouping

**Task:** `T-0082 command-runner-shot-grouping` (Phase 1 — Design Review)
**Target page:** `web/src/pages/CommandsPage.jsx`
**Visual skin:** Existing Round-5 terminal/hacker panel tokens (`web/assets/css/tokens.css`, `base.css`, `components.css`: `Space Mono` display headers, `Red Hat Mono` body/tables/code with `tabular-nums`, `--surface`/`--surface-2`/`--term-bg`, sharp 0–2px corners, tactile `--ink-shadow`, signal-red `--accent`, zero raw hex outside `tokens.css`).

---

## 1. Problems Grounded in Current Code & Screenshots

1. **Squeezed History table (`live-runs-history-layout.png`, `history-rows-per-agent.png`):** `History` shares `div.col-8.stack` (`CommandsPage.jsx:743,783`) beneath `Live runs`. Session IDs wrap onto 2 lines, commands truncate aggressively, and the right-hand `Re-run` button clips past the table viewport.
2. **Finished runs linger in Live Runs & shots interleave (`live-runs-cards-nested.png`):** `runs` (`:262`) only skips `finished` records on initial fetch (`:313`) and never prunes completed shots; `Live runs` renders a flat `.runs` grid (`:762`) mixing cards from multiple submits (`ls -la` + `ls`) even while the header badge reports `Idle`.
3. **1 row per agent in History (`history-rows-per-agent.png`):** A 3-agent submit produces 3 independent rows (`airesi01-12`, `airesi01-11`, `airesi01-10`). `handleRerun` (`:542-549`) only selects that one machine and is mislabeled `Re-run` despite only pre-filling the form.
4. **No shot-level abort:** Only per-card `Cancel`/`Terminate` exists (`:187-200`).

---

## 2. Page Layout

Move `History` out of `div.col-8.stack` (`:743`) into a full-width `col-12` band below the top two-column row inside `<div className="grid">` (`:602`):

```text
+------------------------------ .grid (12 cols, max 90rem) ------------------------------+
|  [ col-4: New run ]              |  [ col-8: Live runs (active shots only) ]           |
|  - Target worker agents          |  Header: "Live runs" | active summary | status chip |
|    (Select all online / Clear)   |  Body:   .shot-list (one .shot group per active     |
|  - Command textarea              |          shot, newest first; empty state when idle) |
|  - Timeout (seconds)             |  Footer: Streaming + Evidence link                  |
|  - Evidence info alert           |                                                     |
|  - Submit ("Run on N agents")    |                                                     |
+----------------------------------+-----------------------------------------------------+
|  [ col-12: History (full-width band) ]                                                 |
|  Header: "History" | Filter input ("Filter commands, machines, sessions...")           |
|  Body:   Full-width .table (1 row per finished shot; expandable per-agent sub-rows)    |
|  Footer: Memory/persistence note                                                       |
+----------------------------------------------------------------------------------------+
```

- **Responsive (`base.css:169-173`):** Below `1199px`, `.col-4` and `.col-8` automatically stack to `span 12`; `History` remains full-width (`col-12`) at the bottom.
- **`Live runs` header (`:745-760`):**
  - Sub-line (`data-live-command`): shows `${activeShots.length} active shot(s)` when active, or `Nothing running` when idle (stops displaying a stale finished command from `newestHistory`).
  - Right chip (`data-live-chip`): `accent chip--live` with `${runningCount} running, ${queuedCount} queued` across active shots, or `Idle` (`chip--outline`) when 0 active shots remain.

---

## 3. Live Runs: Active-Only, Shot-Grouped, Per-Shot "Terminate all"

### Lifecycle rule (active-only)
- A shot is **active** while **at least one** of its sessions has `state === 'queued' || state === 'running'`.
- All N cards of an active shot remain visible together inside that shot's group (even agents that already finished while a sibling is still running) so the operator sees the complete shot state until every agent completes.
- The moment **all** sessions in a shot reach `state === 'finished'`, the whole shot leaves `Live runs` (and appears in `History` below). Client-side `runs` state prunes finished shots' live terminal buffers once transitioned so memory stays bounded.

### Group / Card Structure
Guided by `ui-ux-pro-max-skill` dark-surface hierarchy (clear container separation between group chrome and nested terminal tiles without raw hex):

```text
+== .shot (border-strong, left 3px accent/warn stripe, --surface-2 header) ==============+
|  .shot__head                                                                           |
|  > ls -la                          [2 running · 1 exited]  [Terminate all (btn--danger)] |
|  Queued 01:03:45 PM · 3 agents                                                         |
+----------------------------------------------------------------------------------------+
|  .shot__runs.runs (auto-fill minmax(19rem, 1fr))                                       |
|  +-------------------------+  +-------------------------+  +-------------------------+ |
|  | .run (airesi01-10)      |  | .run (airesi01-11)      |  | .run (airesi01-12)      | |
|  | [Running]               |  | [Running]               |  | [Exited 0]              | |
|  | Queued -> Running -> Ex |  | Queued -> Running -> Ex |  | Queued -> Running -> Ex | |
|  | .term-ph (live output)  |  | .term-ph (live output)  |  | .term-ph (live output)  | |
|  | started ...  [Terminate]|  | started ...  [Terminate]|  | 0.4 s                   | |
|  +-------------------------+  +-------------------------+  +-------------------------+ |
+========================================================================================+
```

- **`.shot__head`:**
  - Command shown in mono (`code.shot__cmd`, 2-line clamp with `title={shot.command}`) prefixed with `>` (`--accent`).
  - Meta line: `Submitted {fmtTime(shot.queuedAt)} · {sessions.length} agent(s)`.
  - Status chip summarizing active breakdown (e.g., `2 running, 1 queued` or `1 running, 2 finished`).
  - **"Terminate all"** (`button.btn.btn--sm.btn--danger`): calls `POST /api/commands/:session/cancel` (`:538`) in parallel (`Promise.allSettled`) for every session in the shot where `state === 'queued' || state === 'running'`. Shows disabled/busy state while cancelling and toasts any per-session errors via `pushToast`. Per-card `Cancel`/`Terminate` (`:187-195`) remains unchanged inside each `RunCard`.
- **Single-agent shot (`N === 1`):** Uses the exact same `.shot` wrapper (1-card grid inside `.shot__runs`, `Terminate all` button in header) for uniform behavior.

---

## 4. History: Full-Width Grouped Table & "Send to New run"

### Partition between Live Runs and History
- `History` shows **finished shots** (shots where every session is `state === 'finished'`), ordered newest-first by `queuedAt`. This enforces a clean handoff: active shots live in `Live runs`, finished shots move to `History` as one row per shot. (The table caption updates from *"including the serial queue"* to *"Completed one-shot command history, grouped by shot"*.)

### Column Model (Single-value vs Multi-value)
Keeping the 7 columns (`Session`, `Command`, `Machine`, `Queued`, `Duration`, `Result`, `Actions`) plus an inline disclosure control in the `Session` cell for multi-agent shots:

| Column | Type | 1-agent shot row | N-agent shot row (collapsed) | Expanded per-agent sub-row (`tr.shot-subrow`) |
|---|---|---|---|---|
| **Session** | Multi-value | `s-83ac8968…` (mono) | `[▸] N sessions` toggle button (`aria-expanded`) | `└ s-83ac8968c93715a3` (mono) |
| **Command** | **Single-value** | `shot.command` (wider truncate, `title`) | `shot.command` (single value, full-width breathing room) | *(empty — inherited from parent row)* |
| **Machine** | Multi-value | `airesi01-12` (mono) | Compact summary: `airesi01-10, airesi01-11 +1` (`title` lists all) | `airesi01-12` (`nowrap mono`) |
| **Queued** | **Single-value** | `fmtTime(shot.queuedAt)` (`title={fmtDateTime(...)}`) | `fmtTime(shot.queuedAt)` (single timestamp) | *(empty — inherited from parent row)* |
| **Duration** | Multi-value (`num`) | `fmtDur(exit.duration_ms)` | Range or single: `2.2–4.1 s` (or `2.2 s` if equal) | `fmtDur(c.exit.duration_ms)` |
| **Result** | Multi-value | `<ExitChip exit={c.exit} />` | Summary chips by outcome, e.g. `2 Exited 0` (`chip--ok`) + `1 Terminated` (`chip--warn`) | `<ExitChip exit={c.exit} />` |
| **Actions** | Shot action | `Send to New run` button | `Send to New run` button | *(empty — shot-level action only)* |

- **Expand/collapse:** Clicking the chevron button (or clicking the summary row's `Session`/`Machine`/`Result` disclosure control) toggles `expandedShots` (`Set<shotKey>`). Expanded sub-rows render as aligned `<tr>` siblings directly below the parent `<tr>` with `--surface-2` background and `inset 3px 0 0 var(--border-strong)` left stripe so columns align exactly under headers.
- **Filter (`data-history-filter`):** Matches if `q` appears in `shot.command`, or in **any** session's `session` ID, `machine` ID, or formatted exit label (`Exited 0`, `Terminated`, `Connection lost`, etc.).
- **"Send to New run" button (`btn btn--sm` with `#i-arrow` or `#i-edit` icon):**
  1. Sets `command` to `shot.command`.
  2. Sets `selectedIds` to the subset of `shot.machines` that exist in `workers` and have `state === 'online'`.
  3. Does **not** submit/run the command. Focuses `cmdInputRef.current` (and smoothly scrolls `#run-form` into view if needed).
  4. If any original target machines are now offline/reconnecting/removed, sets a clear `formStatus` info/warn message (e.g., `Loaded shot command; unavailable agents skipped: airesi01-7.`).
  5. **Replaces** the misnamed per-session `Re-run` button (`CommandsPage.jsx:857`), which already only pre-filled the form for one machine.

---

## 5. Grouping Approach & Trade-off

### Choice: **Frontend-derived grouping** (zero backend/API/schema changes)

**How it works:**
1. **Live submit anchor (`POST /api/commands`):** `submitCommand` (`CommandsPage.jsx:484-509`) already receives all `[machine, session]` results of one submit in a single HTTP response. Those sessions immediately share a deterministic client `shotKey` in `sessionShotMapRef` (and we preserve `queued_at` on `runs` items from `/ws/events` `command` events, which `internal/panel/ws.go:60,91-94` already emits!).
2. **Deterministic clustering for `/api/commands?mode=oneshot` & `/ws/events`:**
   Inspecting `internal/panel/api.go:498-509` and `internal/exec/queue.go:159`, `submitCommands` calls `n.q.Submit(run)` synchronously per machine, where `Queued: time.Now()` is stamped in memory within microseconds, while `fmtTime(queued_at)` formats to 1-second precision. Because raw `queued_at` timestamps across one fan-out differ by sub-milliseconds (and can cross a `000ms` second boundary), naive string equality on `queued_at` or `fmtTime(queued_at)` would occasionally split one shot.
   Instead, `groupSessionsIntoShots(commands, sessionShotMap)` sorts sessions by `queued_at` descending and clusters consecutive entries into the same shot when **all** hold:
   - Same `command` (and same `user`, if present).
   - If both have explicit `shotKey` from `sessionShotMap`, keys match; otherwise `|queued_ms(a) - queued_ms(anchor)| <= 1500` ms.
   - Distinct `machine` IDs within the group (`!groupMachines.has(c.machine)`), so two rapid back-to-back submits targeting any overlapping machine never merge.

### Trade-off vs. Persisting a Backend `batch_id`/`run_id`
- **Why frontend-derived wins here:**
  - **100% consistent with current per-session data handling:** Zero changes to `fleet.Command` (`internal/fleet/fleet.go:206`), `persistedCommand`/`history.jsonl` (`:1581`), `eventMsg` (`internal/panel/ws.go:47`), or `GET /api/commands?mode=oneshot` consumers.
  - **Retroactive:** Existing `history.jsonl` sessions group immediately on reload with zero migration.
  - **Scope fit:** `internal/fleet/fleet.go` and `internal/panel/ws.go` are not in this task's `touches`, and `internal/panel/command.go` does not exist in `internal/panel/`. Keeping grouping in the frontend stays strictly inside the frontend `touches`.
- **Known limitations (acceptable for this task):**
  1. Two separate submits of the *exact same command* by the *same user* on *completely disjoint* agent sets within `1.5 s` would coalesce into one shot in reloaded history (mitigated during the live session by `sessionShotMap`).
  2. `timeout_sec` is not stored on `fleet.Command` (`internal/fleet/fleet.go:206-219`), so `Send to New run` pre-fills `command` + `machines` and leaves the form's current `Timeout (seconds)` intact.
  3. **Upgrade path:** If strict server-side batch identity is ever needed later (e.g. for Evidence correlation), adding an optional `batch_id` field to `fleet.Command` and `eventMsg` only requires changing the key check in the single `useCommandShots` grouping helper.

---

## 6. Exact Files to Change in the Build Phase

1. `web/src/hooks/useCommandShots.js` *(new file in `web/src/hooks/`)* — Pure shot-grouping (`groupSessionsIntoShots`), shot summary helpers (exit breakdown, duration range, state counts), and shot filter predicate.
2. `web/src/pages/CommandsPage.jsx` — Reposition `History` to full-width `col-12` band; render active-only `.shot` groups in `Live runs` with per-shot `Terminate all`; render grouped 1-row-per-shot `History` with expandable `shot-subrow` details and shot-level `Send to New run`; track `queued_at` on live WS/API runs and `sessionShotMapRef` on submit.
3. `web/assets/css/components.css` — Add `.shot-list`, `.shot`, `.shot__head`, `.shot__cmd`, `.shot__meta`, `.shot__runs`, and `.shot-row` / `.shot-subrow` table styles using existing CSS variables only.
4. `web/assets/dist/app.js` & `web/assets/dist/app.css` — Rebuilt via `web/build.sh`.
5. **No backend files modified** (and existing `go test` / `scripts/test.sh server` verified green).
