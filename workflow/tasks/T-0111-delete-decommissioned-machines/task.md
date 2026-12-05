---
id: T-0111
title: delete-decommissioned-machines
state: merged            # draft | ready | running | blocked | review | changes | merged | closed
touches: [internal/panel/api.go, internal/fleet/fleet.go, web/src/pages/MachinesPage.jsx, web/pages/machines.html, web/assets/dist/app.js, web/assets/css/components.css]
tests: [server]
after: []
shares: {}
model: {claude: "sonnet high"}
operator_check: "A Decommissioned machine (already removed/detached, offline) can now be permanently DELETED from the registry via a new Delete action on its row: the record disappears from the Machines registry table (and the persisted machines.json) instead of lingering forever as 'Decommissioned'. Delete is offered ONLY for machines that are already decommissioned (removed) and offline; it refuses an active or online machine. Deleting does not resurrect anything — an absent machine is refused by the manager exactly like a removed one. Non-decommissioned machines still use the existing Remove (decommission) flow unchanged."
---

## Why
Decommissioning a machine (the existing **Remove** flow, `POST /api/machines/{id}/remove` →
`Backend.Remove` → `Manager.Remove`, which optionally uninstalls remotely then marks the record
`Removed=true`) deliberately **keeps** the registry record as a `Decommissioned` row. There is no way
to ever **delete** that record: decommissioned machines accumulate in the Machines registry table
forever even though they are detached and will never work again. The operator wants to permanently
remove them. The registry already has the hard-delete primitive — `registry.Remove(id)`
(`internal/registry/registry.go:406`, "deletes the machine record outright") — but **nothing is wired
to it**. This task exposes it as a guarded operator action for already-decommissioned machines.

## What to build

### Backend
1. **New hard-delete method on the manager.** Add `Manager.Delete(ctx, id string) error`
   (`internal/fleet/fleet.go`, sibling to `Manager.Remove` at `:1071`). It must:
   - Look up the machine (`m.cfg.Registry.Get(id)`); if absent → return `ErrUnknown` (→ 404).
   - **Guard: only delete an already-decommissioned machine.** Require `mc.Removed == true`; if the
     machine is still active (`!Removed`) return a clear error (→ 409/400) telling the operator to
     Remove (decommission) it first. Also refuse if the machine is currently **online**
     (`mc.Online`) — a decommissioned machine is not wanted/linked (`wanted()` `:514`), so this is
     belt-and-suspenders.
   - Call `m.cfg.Registry.Remove(id)` (in-memory delete), then **persist** with the existing
     `m.persistRegistry()` helper (`:2251`) so `machines.json` loses the record. Drop any in-memory
     node/link for the id if one somehow exists.
   - This is **safe** (no cert-revocation regression): revocation is not a TLS CRL — the manager
     refuses an unknown machine identically to a removed one (`target()` `:1103` `if !ok || mc.Removed`;
     `wanted()` `:514` builds no link for not-`Provisioned`/`Removed`), and `Revoked()` is not wired
     into the listener. An absent record therefore cannot reconnect or be targeted. (Document this in
     the method's doc comment.)
2. **Expose it on the panel `Backend` interface + a route/handler.**
   - Add `Delete(ctx context.Context, id string) error` to `panel.Backend`
     (`internal/panel/api.go:23`, next to `Remove` `:28`).
   - Register `POST /api/machines/{id}/delete` → `s.deleteMachine` in the machines route block
     (`internal/panel/api.go:58-67`). The handler reads `{id}`, calls `s.be.Delete(ctx, id)`, maps
     `ErrUnknown` → 404 and the not-decommissioned/online guard error → 409 (reuse `writeErr`/the
     existing error mapping), and on success returns `{"deleted": id}`. No request body/credentials
     needed (unlike Remove, there is no remote uninstall — the machine is already gone). Keep the
     JSON-content-type / operator-log conventions the other machine handlers use
     (`removeMachine` `:302` is the pattern; log `"delete machine"` with operator + id).

### Frontend
3. **Delete action on decommissioned rows** (`web/src/pages/MachinesPage.jsx`). The row already shows
   the `Decommissioned` chip (`:726`) and the page already has a Re-provision/Remove dialog
   (`:1259`). Add a **Delete** action that is shown **only when `machine.removed` is true** (and the
   machine is offline). It opens a confirm dialog (destructive — explain it permanently removes the
   record from the registry and cannot be undone; evidence already archived is not affected), then
   `POST /api/machines/{id}/delete` and refreshes the list on success. Keep the existing Remove
   (decommission) action unchanged for non-decommissioned machines; do not offer Delete for them.
4. **Legacy page parity** (`web/pages/machines.html`): if the legacy registry page exposes machine
   row actions, add the same Delete action for decommissioned rows; if that page is read-only /
   has no per-row actions, STOP that part and report rather than inventing an actions UI there.
5. `web/assets/css/components.css`: only if a new control needs styling (prefer existing button /
   danger / dialog classes). Then **rebuild** `web/assets/dist/app.js` (and `app.css` only if CSS
   changed) via the repo web build path.

## Out of scope
- Changing the existing Remove (decommission) flow, remote uninstall, or credentials handling.
- Deleting a machine that is NOT already decommissioned (must Remove/decommission first).
- Purging the machine's archived evidence / history (leave evidence intact; a separate evidence
  purge is a different task if ever wanted).
- Cert revocation / CRL rework, the enroll token lifecycle, Stop/Start/Detach.
- Bulk delete / "delete all decommissioned" (single-row delete only for now).

## Done means
- A decommissioned (removed), offline machine can be permanently deleted from the Machines page; the
  record is gone from the registry table and from persisted `machines.json`.
- The backend refuses delete for a non-decommissioned machine (clear error) and for an unknown id
  (404); deleting is idempotent-safe (a second delete → 404).
- Delete is offered in the UI only for `removed` machines; non-removed machines keep only the
  existing Remove flow. Destructive confirm present.
- `go build ./...` reproducible; `scripts/test.sh server` passes with new tests covering: delete of a
  removed machine persists and removes it; delete of an active machine is refused; delete of an
  unknown id is 404. Bundle rebuilt. No real data.

## Facts this brief relies on
- Hard-delete primitive (in-memory only, not persisted): `internal/registry/registry.go:406`
  (`Registry.Remove`, "deletes the machine record outright").
- Soft decommission (keeps record as Removed): `internal/fleet/fleet.go:1071` (`Manager.Remove`),
  reached via `internal/panel/api.go:317` (`removeMachine` → `s.be.Remove`), handler `:302`.
- Registry persist helper: `internal/fleet/fleet.go:2251` (`persistRegistry` → `regStore.Save`).
- Panel backend interface + machine routes: `internal/panel/api.go:23` (`Backend` interface), `:28`
  (`Remove` method), `:58-67` (machine route registrations incl. `:63` `/remove`).
- Delete is safe (unknown == removed at the gates): `internal/fleet/fleet.go:514` (`wanted`: not
  `Provisioned`/`Removed` → no link), `:1103` (`target`: `!ok || mc.Removed → ErrUnknown`);
  `Revoked()` (`internal/enroll/enroll.go:477`) has no production caller (listener is plain
  mTLS-to-CA, `internal/pki/tlsconfig.go:23`).
- Machine `Removed`/`RemovedAt` fields: `internal/registry/registry.go:158`; serialized to the UI as
  `machine.removed` / `removed_at` (`web/src/pages/MachinesPage.jsx:726`, `:1101`).
- UI remove dialog to mirror for the delete action: `web/src/pages/MachinesPage.jsx:1259`.

## Notes for the doer
- Read AGENTS.md and `workflow/rules/enforced.md` first. Stay within `touches` (new test files are
  free). Stop on hook refusal. If the facts don't match the code, STOP and report — do not guess.
- Two-phase is NOT required here (no new visual design — reuse the existing row-action + confirm
  dialog patterns already on the Machines page). Implement directly.
- There is NO headless-browser/check-app harness in this repo; the guard is the Go server test
  (handler behavior + the bundle-embed test) plus the esbuild build. Rebuild the bundle and run
  `scripts/test.sh server`. If a bundle-embed test asserts machine-row strings you change, update it
  and say which.
- Keep machine-level only; do not touch evidence, enroll tokens, or the decommission/Remove flow.
