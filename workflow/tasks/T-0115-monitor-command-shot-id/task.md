---
id: T-0115
title: monitor-command-shot-id
state: merged            # draft | ready | running | blocked | review | changes | merged | closed
touches: [internal/exec/messages.go, internal/exec/queue.go, internal/fleet/fleet.go, internal/panel/api.go, internal/panel/monitor.go]
tests: [server, agent]
after: []
shares: {}
model: {claude: "sonnet high"}
operator_check: "A single Command Runner submit to several machines now tags all of its per-machine sessions with one shared 'shot' id, carried through to GET /api/monitor/live so the UI can group them. One POST /api/commands with 3 machines → 3 command sessions all sharing the same shot id; a submit to one machine has its own shot id; shells / legacy commands have an empty shot id. No behavior changes yet — this only adds the grouping id (the UI that uses it is T-0116)."
---

## Why
A single Command Runner "shot" that targets several machines fans out to one command **session per
machine** (`internal/panel/api.go:520-531`, a loop calling `s.be.Submit` per machine, each returning
its own session id). Nothing records that those sessions belong to the **same shot** — there is no
shot/batch id on the `Command` record (`internal/fleet/fleet.go:225`). The Monitor overlay therefore
cannot group them (see T-0116). This task adds a **shot id**, stamped once per submit and threaded
through to the monitor snapshot. **Backend only — no UI, no grouping logic yet.**

## What to build
**Backend only.** Thread a `Shot` id from the submit handler through the exec queue to the monitor
command JSON. Minimal, additive, backward-compatible (empty when absent).

1. **Stamp one shot id per submit** (`internal/panel/api.go`): in the submit handler, generate a
   single unique shot id **once, before the `for _, m := range b.Machines` loop** (`:520`), and pass
   it into every `s.be.Submit(fleet.SubmitRequest{...})` call (`:521`) as a new `Shot` field. All
   machines in one POST /api/commands share that id. (Use `exec.NewSessionID()` or a similar unique
   id; prefix is fine, e.g. `"shot-"+...`.)
2. **Carry it on the request + run** (`internal/fleet/fleet.go`): add `Shot string` to
   `SubmitRequest` (`:1128`). In `Manager.Submit` (`:1171`) set it onto the run payload
   (`run.Shot = req.Shot`, `:1182`/`:1189`).
3. **Carry it through the exec queue** (`internal/exec`): add `Shot string \`json:"shot,omitempty"\``
   to `RunPayload` (`internal/exec/messages.go:46`) and `Shot string` to `Entry`
   (`internal/exec/queue.go:56`); populate `Entry.Shot` from the `RunPayload` where the queue builds
   an Entry on submit/enqueue (find the enqueue site in `queue.go`). The field is server-side grouping
   info; `omitempty` keeps the wire message unchanged when empty (the agent ignores it).
4. **Expose it on the Command record** (`internal/fleet/fleet.go`): add `Shot string
   \`json:"shot,omitempty"\`` to `Command` (`:225`); set `Shot: e.Shot` in `commandFromEntry`
   (`:1578-1582`). Confirm `cloneCommand` (`:1594`) carries it (a plain string copies with the struct
   — verify nothing drops it) so finished commands in history keep their shot id.
5. **Expose it in the monitor snapshot** (`internal/panel/monitor.go`): add `Shot string
   \`json:"shot,omitempty"\`` to `monCommand` (`:149`) and set it from `c.Shot` when building `cmds`
   (`:250`).

## Out of scope
- Any UI / overlay / tooltip change or grouping logic — that is **T-0116**.
- Maneuver `RunID` / the maneuver orchestration (operator says it's not working — leave it alone).
- PTY/shell shot grouping, evidence/report/archive changes, or changing session-id semantics.
- Persisting shot id to disk/registry, or any new API endpoint (it rides the existing submit + live).

## Done means
- One `POST /api/commands` to N machines yields N command sessions that all carry the **same**
  non-empty `shot` id; a submit to a single machine gets its own shot id; shell/legacy commands and
  pre-existing history have an empty `shot`.
- `shot` appears on each element of `commands[]` in `GET /api/monitor/live` (and on `fleet.Command`).
- `go build ./...` reproducible; `scripts/test.sh server` and `scripts/test.sh agent` pass, with a new
  test asserting: the shot id is shared across the machines of one submit, differs between two
  submits, and is empty for a shell/non-shot command. No real data.

## Facts this brief relies on
- Submit fan-out loop (stamp shot id once before it): `internal/panel/api.go:520-531` (`for _, m :=
  range b.Machines { id, err := s.be.Submit(fleet.SubmitRequest{...}) ... }`).
- Submit request + impl: `internal/fleet/fleet.go:1128` (`type SubmitRequest struct`), `:1171`
  (`func (m *Manager) Submit`), builds `run := exec.RunPayload{...}` at `:1182`, mints session at
  `:1189` (`run.SessionID = exec.NewSessionID()`), enqueues at `:1191` (`n.q.Submit(run)`).
- Exec wire + queue entry: `internal/exec/messages.go:46` (`type RunPayload struct`),
  `internal/exec/queue.go:56` (`type Entry struct`), `internal/exec/queue.go:135`
  (`func NewSessionID`).
- Command record + builder: `internal/fleet/fleet.go:225` (`type Command struct`), `:1545`
  (`Manager.Commands()`), `:1578` (`commandFromEntry`), `:1594` (`cloneCommand`), history merge at
  `:1567-1573`.
- Monitor snapshot command struct + build: `internal/panel/monitor.go:149` (`type monCommand`),
  `:239-251` (the `cmds` build loop, append at `:250`).

## Notes for the doer
- Read AGENTS.md and `workflow/rules/enforced.md` first. Backend only; stay within `touches` (new test
  files are free). Stop on hook refusal; if a fact doesn't match the code, STOP and report.
- **Implement directly — not two-phase** (no UI). Keep the change additive and backward-compatible:
  empty `shot` everywhere it isn't set, `omitempty` on JSON so existing clients/messages are unaffected.
- If threading `Shot` through `RunPayload` to the agent is undesirable, an acceptable alternative is a
  server-side session→shot map in `Manager` set at `Submit` (mirroring `m.remember` at `:1190`) and
  applied in `Commands()`; but prefer the Entry-carried approach so finished commands in `m.history`
  keep their shot id without extra lifetime bookkeeping. Document whichever you choose in `log.md`.
- Append a `log.md` entry ending in the `wf:` footer; commit inside `touches`. Supervisor owns review,
  state, and the whole-suite trial merge.
