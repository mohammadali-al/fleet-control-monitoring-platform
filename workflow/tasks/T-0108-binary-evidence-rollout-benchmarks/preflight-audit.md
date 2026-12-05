# Supervisor preflight — T-0108

Read-only audit of `main` at 3499a18. Recheck line references after predecessors.

- `scripts/build.sh:10` builds only server/agent. Release staging at
  `.github/workflows/release.yml:56` explicitly selects assets; add all four converter
  platforms, wrapper and docs before generating checksums. A new converter build helper
  can reuse existing version/commit/CGO conventions without changing `build-agents.sh`.
- Publishing assets does not install them. Wire the converter and wrapper through both
  release download (`deploy/install-server.sh:898`) and local `--bin-dir` staging
  (`deploy/upgrade-server.sh:431`), then install at documented owned paths alongside the
  existing helpers (`install-server.sh:2291`). Verify checksums on downloaded artifacts.
- Upgrade backup at `upgrade-server.sh:623` currently covers server/agent binaries, while
  helper refresh is later at line 780. Test rollback of overwritten converter/helpers
  and removal of newly introduced owned files when a later upgrade step fails. Replace
  broad helper-directory removal (`uninstall-server.sh:676`) with owned-file removal so
  unrelated files and conversion outputs survive.
- `upgrade-server.sh:42` hardcodes live paths and its top-level checks require root and
  systemd at line 130. Setting DESTDIR alone currently does not isolate it. Provide safe
  staged execution or test the actual shared upgrade/rollback helpers with an explicit
  limitation; do not claim a top-level isolated upgrade ran when only copies were tested.
  Preserve archive exclusions and rollback behavior (lines 641 and 708).
- Installer/upgrade preserve live configuration while updating `.example` (installer
  line 2314, upgrader line 791). Keep binary activation explicit. New sample settings
  require the expected-config fixture in `internal/config/config_test.go:27` to agree;
  this test is allowed by the task's test-group scope.
- Named `scripts/test.sh` groups do not include a new converter command or shell
  harnesses, and release currently runs vet/build only. Run converter command tests
  and both named lifecycle/converter harnesses explicitly. Test wrapper architecture
  selection for Linux/Darwin independently of Linux deployment. Existing GNU `date -d`
  build timestamp handling is not proof of portable native build execution.

## Observed build provenance issue — 2026-12-05

During independent T-0104 verification, an isolated linked worktree under `/tmp` failed Go VCS
discovery: installed Go 1.26.8 recognized the ancestor `/tmp/.git` directory rather than the
worktree's `.git` file. No binary was produced by that attempt; its checkout was removed.
The normal task worktree inside the repository built successfully and reproducibly, but Go's
automatic module/VCS information referred to the enclosing main checkout while the scripts'
explicit linker metadata referred to the task commit. Read-only module-stat cache warnings
were nonfatal. These are build-environment observations, not failures of the evidence codec.

T-0108 must make provenance deterministic across checkout locations, for example by disabling
automatic VCS stamping when supplying the project's explicit reproducible metadata. Cover
native server, standalone agent matrix, converter and release recipes; do not merely bypass
the check in a verification command. Scope now includes `scripts/build-agents.sh` for this
specific integration. Preserve version/commit/time output and CGO-off conventions.

All deployment checks must use isolated roots/fake services, never the operator's host or evidence.

## T-0105 worker-local verification cache integration

The native writer uses bounded `.native-receipts` metadata to avoid rereading closed packet
bodies on each roll or startup replay. Receipts bind verified bytes and a LOCAL file-change
stamp; they are not portable verification authority. Copy/restore can invalidate the stamp.
T-0108 worker restore integration must explicitly verify/refresh such caches before resuming
unfinished journals, preserving evidence and exact IDs throughout. Normal startup deliberately
reports revalidation-required and retains the journal rather than silently scanning closed
bodies. Completed evidence remains readable through the ordinary fully verifying APIs.
Re-audit the final writer/store API and existing-file scope before implementing that integration.
This note records a dependency; T-0108 has not been started.
