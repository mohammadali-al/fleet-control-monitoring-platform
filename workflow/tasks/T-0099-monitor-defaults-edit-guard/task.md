---
id: T-0099
title: monitor-defaults-edit-guard
state: ready            # draft | ready | running | blocked | review | changes | merged | closed
touches: [web/src/pages/MonitorPage.jsx, web/assets/dist/app.js, web/assets/dist/app.css]
tests: [server]
after: []
shares: {}
model: {codex: "gpt-6.1-sol high"}
operator_check: "On Monitor -> Probe config -> GLOBAL DEFAULTS, editing a field (probe frequency / the timeouts) no longer reverts to the old value mid-edit when the live config refreshes. The form has an Edit button: fields are read-only until Edit is clicked; once editing, changing any value enables the 'Save defaults and push' button (disabled when unchanged); Save pushes and returns to read-only; Cancel discards edits. A background config refresh never overwrites the inputs while the operator is editing."
---

## Why

The GLOBAL DEFAULTS form (Probe config tab) **reverts values mid-edit** (operator screenshot): `defForm` is
re-synced from `config.settings` by a `useEffect` on every config load (`MonitorPage.jsx:361-367`
`setDefForm({...})`), and the config is refreshed live — so while the operator types, a refresh overwrites
the input back to the server value. The form is an always-live controlled input with no dirty/edit guard.

## What to build

**Front-end only (`web/src/pages/MonitorPage.jsx`).**
1. **Don't clobber while editing.** The config→`defForm` sync (`:361-367`) must NOT overwrite the inputs while
   the operator is editing (a dirty/edit guard). It should only seed the form from the server when the form is
   not being edited (e.g. on first load or after a successful save).
2. **Edit / Save UX (operator's requested design):**
   - Add an **Edit** button; the default-fields (probe frequency + the 4 timeouts) are **read-only** until Edit
     is clicked, showing the current pushed defaults.
   - Once editing, the **"Save defaults and push"** button is **enabled only when a value changed** (dirty),
     disabled when unchanged.
   - **Save** (`handleSaveDefaults`, `:664`) pushes as today, then returns the form to read-only and re-seeds
     from the saved/returned settings.
   - **Cancel** discards edits and restores the current server values + read-only state.
   - While editing, a live config refresh updates nothing in the form (guard from #1).
3. Keep the existing validation/bounds (`config.bounds` min/max interval, `:843`) and the push behavior
   unchanged; only the edit lifecycle changes.

## Out of scope

- The job form / job edit, the Live chart, the backend, the settings API itself.
- Changing what the defaults mean or their bounds.

## Done means

- Editing any default field no longer reverts on a live refresh; the Edit/Save/Cancel lifecycle works as in
  `operator_check`; Save still pushes to agents and the fields return to read-only showing the new values.
- No regression to the job form, the rest of the Probe config tab, or validation.
- `gofmt`/`go vet`/`go build`/`scripts/test.sh server` green; bundle rebuilt (`web/build.sh`).

## Facts this brief relies on

- `defForm` state: `web/src/pages/MonitorPage.jsx:322-337`; the clobbering sync effect "Sync defaults form when
  config loads": `:361-367` (`setDefForm({ interval_ms: ... })` from `config.settings`).
- Save handler: `handleSaveDefaults` `:664-` (reads `defForm`, pushes); the button label is
  "Save defaults and push".
- Bounds: `config?.bounds || { min_interval_ms: 300, max_interval_ms: 60000 }` (`:843`).
- `loadConfig` is called on tab switch and polled (`:659`, `:278`), which is what re-fires the sync effect.

## Notes for the doer

- Focused frontend fix — reuse the existing form state/handlers; add an `editingDefaults`/dirty flag and gate
  the sync effect + button on it. Keep the terminal/hacker skin; match the existing button styles.
- The simplest correct core is the dirty-guard on the sync effect; the Edit/Save/Cancel buttons are the
  operator's requested wrapper around it.
