# T-0123 doer log

## 2026-12-07

- Verified the brief's cited handler, enrollment polling, registry fields, removal publication, and embedded bundle build path against the code.
- Changed the enrolled-table event handler to call `refreshEnrolledSoon()` only for `machine_removed` or a token-enrolled `machine` snapshot with `removed` set. Removed the per-event `checkEnrollToken()` call and updated the optional polling comment.
- Kept `refreshEnrolled`, its 300ms debounce, bootstrap and 15s polling, pending-token 3s polling, hello/recovery callback, and local-action refreshes unchanged. No id tracking or request supersession added.
- Self-check: `npm --prefix web run build` passed; regenerated `web/assets/dist/app.js` differs from HEAD and contains the removal-selective handler. `git diff --check` passed. Compared the source against the exact brief replacement plus optional comment; no other source changes. No JS unit-test group exists. Live mass-update Network-tab behavior was not exercised.
- Included the rebuilt bundle with the source and this required log. Task state unchanged; no merge, push, or rebase.

wf:
  task: T-0123
  changed: [web/src/pages/MachinesPage.jsx, web/assets/dist/app.js, workflow/tasks/T-0123-enrolled-table-stop-per-event-refetch/log.md]
  tests: ["npm --prefix web run build: PASS", "git diff --check: PASS", "exact source comparison and built handler inspection: PASS"]
  left: []
