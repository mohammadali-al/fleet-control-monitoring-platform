---
id: T-0092
title: disk-event-test-order
state: merged
touches: [internal/fleet/fleet_test.go]
tests: [server]
after: []
shares: {}
model: {codex: "inherited"}
operator_check: ""
---

## Why
T-0091 verification exposed a pre-existing timing assumption in TestDiskStateDispatch. Repeating
the unchanged test on main 20 times reproduced a failure: a pending online EventMachine can arrive
after subscription but before the injected disk-state event. The test mistakes that legitimate
startup event for the disk-state response and fails the required suite.

## What to build
Change only this test to await the disk-state event corresponding to its injected payload rather
than assuming the first machine event is the one under test. Keep a bounded timeout and retain
or strengthen assertions on disk status, total/free bytes and timestamp, plus invalid-payload
checks. Do not add sleeps, retry whole tests or change application behavior. Verify the targeted
test repeatedly (at least 100 runs), the fleet package and server group. Supervisor independently
reviews the small diff and runs the whole suite on a trial merge.

## Out of scope
No production code, other tests, frontend, dependency or deployment changes. No merge/push/tag.

## Done means
The test tolerates an unrelated startup event while still failing if the disk event never
arrives or contains incorrect data. Repeated targeted runs and fleet/server tests pass.

## Facts this brief relies on
- The test subscribes to all machine events for w1: `internal/fleet/fleet_test.go:618`.
- It injects a disk payload, checks the registry, then assumes the first bus event has warn
  status: `internal/fleet/fleet_test.go:623`, `internal/fleet/fleet_test.go:639`.
- Machine snapshots are published separately through `internal/fleet/fleet.go:835`.

## Notes for the doer
Use the assigned isolated worktree and run scripts/wf start T-0092. Read AGENTS.md and enforced
rules. The operator authorized implementing and verifying the Redis release; this small test-only
repair is needed to satisfy the existing review gate, not a product scope change. Do not edit
task state, generated files or decisions. Append a log with the wf footer, commit, and report
test evidence. A hook refusal means stop. No production data or services.
