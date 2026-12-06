## 2026-12-06 — T-0121 implementation

- Ran `./scripts/wf start T-0121` successfully; branch `task/T-0121` was created and hooks wired. Read the brief and enforced rules, and verified the cited code before editing; no mismatch occurred.
- `web/src/hooks/useMachines.js`: machine pushes append unknown ids or replace known rows using functional updaters, and `machine_removed` filters out the matching id. Both paths apply while refresh is paused. A pure memo derives workers/workers_online/monitors/monitors_online from the accepted machines array, skipping removed machines; attention, disk, and stalled lists remain supplied by GET. Bootstrap, periodic, and reconnect GETs bypass the menu pause; event-driven refreshSoon keeps its pause behavior. All existing fetches, refreshSoon calls, and timers remain.
- `web/src/hooks/useMachineDetails.js`: a matching tombstone sets notFound, clears watchdog, replaces any stale error with the gone message, and ends loading. The existing detail GET, activeIdRef guard, watchdog subscription, and timers remain unchanged.
- `web/src/pages/MachinesPage.jsx`: retain the actual menu button as the anchor and remeasure it in a layout effect after each render, updating coordinates before paint. Close when the row leaves the filtered table or its anchor disconnects; also dismiss on window resize. Resolve menu actions against filteredMachines so a hidden row cannot retain a visible menu. Row object identity changes alone do not close the menu.
- Self-check: `npm --prefix web run build` exited 0:

  ```text
  > fleet-panel-web@0.1.0 build
  > node build.mjs

    assets/dist/app.js   652.9kb
    assets/dist/app.css   48.2kb

  Done in 47ms
  ```

- No JS lint script exists in web/package.json. Carefully re-read the complete diff for React correctness: machine push updaters are functional and pure, count derivation occurs outside those updaters, and menu layout updates only set state when coordinates change. `git diff --check` passed. No JS test group is specified by the brief. No check-app command, repository script, or tool is available; the two-browser operator check remains for review.
- Restored the tracked generated app.js after the build so the commit contains only the three declared source files and this log. Left the pre-existing web/node_modules symlink unchanged and untracked. No Go, protocol, events.jsx, task state, or ordering reconciliation changes. No background process or temporary directory remains; no merge or push performed.

wf: {task: T-0121, branch: task/T-0121, build: pass, tests: [], lint: unavailable, check-app: unavailable, left: []}
