# Guidance (style & conventions — no enforcement)

- **Prose in plain English** in notes, briefs and logs. The operator panel's own UI words follow
  `project.yml:ui_language`.
- **Go:** standard layout (`cmd/`, `internal/`, `pkg/` only if truly shared externally). `gofmt` +
  `go vet` clean. Errors wrapped with context. `log/slog` for logging. Context-first function
  signatures. No panics in library code.
- **Small, named things.** New behavior goes in new files/packages where it can, so shared files
  change little (helps overlap merges, workflow §K).
- **Commits** are small and scoped to the task; message says what and why, not how.
- **Decisions** are one-per-file ADRs; when something visible must give way, that is its own question
  to the operator.

## Doer toolchain

- Claude and Codex use the same supervisor/doer rules and task format. Briefs may name either
  or both in `model:`. Explicit end-to-end authorization does not require a second literal
  "run T-x" message after the brief is written.

## Deployment changes

- Keep installer renderers, upgrade convergence/rollback, reference configs, requirements and
  uninstall behavior consistent. New dependencies need readiness checks and scoped cleanup.
- Preserve existing systemd drop-ins and shared host services. Do not silently replace an
  operator's working configuration while adopting a new managed default.
- Distinguish evidence from inference: Redis stopped repeated session loss on 2026-11-29;
  a particular upstream defect or triggering commit was not proven on the live host.
- Test shell changes in a temporary staging root or with command fixtures. Record runtime
  checks separately from render checks; claim end-to-end login only when actually exercised.
