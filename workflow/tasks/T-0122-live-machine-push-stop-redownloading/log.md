## 2026-12-06 - T-0122 implementation and self-check

- `web/src/hooks/useMachines.js`: removed the machine-event GET debounce and changed the single safety poll to 30000 ms, preserving bootstrap, hello recovery, ignorePause, and relative-time ticks. Added synchronous per-id push sequences and request supersession before every response outcome (including 503). Accepted successes snapshot protected ids and merge GET rows inside a pure functional updater using its current rows; request watermark advancement and touch pruning stay outside the updater. GET summary/server version and live row counts retain their ownership.
- `web/src/hooks/useMachineDetails.js`: changed the safety poll to 30000 ms and removed machine-event refetching. Kept the watchdog-event refreshSoon path. Added request supersession, selection/close/tombstone rejection floors, and existence-generation checks for machine/success existence and all 404 absence effects. Accepted successful GETs still load watchdog/serverVersion despite overlapping ordinary machine pushes.
- `web/src/lib/events.jsx`: recovery/resync fires on the first hello once per connection, including the initial connection; onopen only resets reconnect backoff. Updated provider/subscriber wording and retained normal event forwarding.
- `web/src/pages/MachinesPage.jsx`: moved initial first-menuitem focus into an effect keyed on openMenu?.id. Repositioning and other menu behavior are unchanged.

Self-check:
- `npm --prefix web run build`: PASS (esbuild completed successfully). Preserved and restored the pre-existing generated outputs around the build; the already-modified app.js bundle remains outside this commit.
- `git diff --check`: PASS.
- No frontend lint script is configured in web/package.json. No JS unit-test group exists; no tests were added. check-app is not installed/available, so no browser/operator verification was performed.
- Carefully read against Done means: list GET merge retains pushed updates/inserts, protects pushed removals, accepts untouched/quiet GET rows, treats equal sequences as GET-authoritative, and rejects superseded responses before loading/error/503 handling. Drawer response guards cover out-of-order same-id requests, A -> B -> A and close/reopen boundaries, pre-tombstone responses, 404 after upsert, and watchdog loading during overlapping benign pushes. Ref mutations are synchronous and outside state updaters; the list updater only uses prev and immutable local snapshots. Each hook retains one 30 s safety poll; refreshSoon remains only for watchdog events in the drawer. hello has a per-connection once guard; menu positioning cannot rerun initial focus.
- No Go/server/wire changes, other page changes, token-enrolled table changes, action-triggered refresh changes, or task state changes. Workflow start succeeded on task/T-0122. The pre-existing untracked web/node_modules entry is left untouched and unstaged.

Documented limitations:
- With no wire revision/epoch, concurrent pushes for one id apply in delivery order, which can differ from server mutation order. The safety poll reconciles an id only when a later successful GET is accepted without a newer push protecting that id; recovery is conditional, with no unconditional 30 s bound.
- Successful GETs prune touch entries, but indefinitely failing GETs combined with many new ids can grow touchRef without bound; transient failure remains the accepted assumption.
- hello resync intentionally reaches all registered recovery listeners, including CommandsPage/TerminalPage: their first connection can add one bounded recovery GET per listener. Their own refresh paths remain unchanged.
- The top-level drawer watchdog object and attention/disk/monitors_stalled data remain GET-owned; no global machine store or new server ordering protocol was introduced.

wf: {task: T-0122, build: pass, tests: [], lint: not-configured, check-app: unavailable, left: []}
