# T-0103 doer log

## 2026-12-03 — replacement doer completion

Continued the prior doer's uncommitted implementation in the existing
`.claude/worktrees/T-0103`, branch `task/T-0103`, without reset or another start.
Read AGENTS, enforced rules, own brief/review, shared binary design, cited source
and D-0002/D-0006; read the supervisor's format approval from the parent checkout.
The accepted additive mode 3 `replica` amendment is retained. Task state, rules,
decisions, generated notes and other tasks are unchanged.

Implementation commit: `abe43cc` (codec, reviewed contract, adapters, portable
goldens, regression/fuzz/benchmark tests, dependency pins, README and results).
The inherited implementation was inspected and completed rather than replaced.
FEV framing, paged documents, metadata-only range isolation, exact bounded
summary construction/querying, legacy provenance and ordered hex-root behavior
remain opt-in library APIs. Neither runtime binary imports this package; no
capture/transport/archive/UI format was enabled. The encoder-only dependency
still appears in module advisory scans; all packet decoding uses the private
licensed stdlib snapshot. No upstream decoder call was introduced.

Final review corrections validate auxiliary record fields 22/23/24 (including
critical instances), check known context attribute types before overrides can
mask them, reject structural record field 19 in expanded values and explicitly
reject source-schema loss through the legacy DTO bridge. Critical field 0 must
be an untagged sorted-unique array. Bounded fuzzing found tagged schema-map roots
could be accepted and lose their tags; this was fixed by strict root/key encoding
checks, and the escaped minimized regression input is committed. Previously
reviewed automatic-flush context handling, metadata/bin/session reconciliation,
extension preservation, negative-bin ordering and pre-admission budgets remain.

Final doer checks on Go 1.26.8 linux/amd64:

- `scripts/test.sh agent`: exit 0; 26 passing packages, 3 without tests.
- `scripts/test.sh server`: exit 0; 26 passing packages, 3 without tests.
- `go vet ./...`: exit 0, no output.
- `CGO_ENABLED=0 go build -trimpath ./...`: exit 0, no output.
- gofmt clean, `go mod tidy -diff` empty, staged `git diff --check` clean;
  configured pre-commit hooks passed for the implementation commit.
- Existing and added codec/legacy tests pass; golden physical bytes unchanged.
  Agent/server fixture tests ran with escalation for normal sockets/netlink.

All six final fuzz runs passed with `GOMAXPROCS=2`, two workers, ten-second
requested fuzz duration and forty-second timeout per target. Final executions:
CBOR 293868; Zstd 325150; container 1210; document 314323; legacy record 258317;
legacy metadata 3580. Fuzz elapsed times were 10.1–11.1 seconds; these are finite
regression runs, not exhaustive safety proof. Full output is retained in
`measurements.txt` and commands/interpretation in `results.md`.

Same-policy 256-record synthetic size comparisons (empty/repetitive/entropy):
NDJSON 107264/1511424/1511424 bytes; plain expanded CBOR
39168/1089280/1089280; finalized FEV including index/footer
1833/2749/1068325. FEV encoding benchmark elapsed time was
37.746/39.356/47.798 ms per 256 records, including validation, summaries and
scratch I/O; baselines perform fewer operations. Measured fresh-process encoder
maximum RSS was 13856/51332/50736 KiB, separately measured with GNU time around
the compiled executable. Cumulative `B/op` is reported separately from RSS.
Scratch peak 83031/86216/86223 bytes; transient writes 83674/87020/87034.
These observations do not establish worst-case/concurrent process RSS limits.

Supervisor-reported evidence is separate: Go 1.23.8 codec/legacy tests and all
four CGO-disabled Linux/Darwin amd64/arm64 builds passed after final CBOR fixes;
all nine decoder provenance hashes match; Python 3.14 independently decoded all
three golden packet frames and checked lengths/hashes; dependency isolation and
`wf lint` passed. The parent reported a second whole-project suite pass after
final CBOR strictness (codec 0.445s, legacy 0.027s). Parent owns the final
independent review and six-binary repeatable-build checks after commit.
No merge or trial merge is authorized.

Cleanup complete: all doer test/fuzz/benchmark processes exited; scratch streams
were closed and removed. The fresh user-owned `/tmp/T-0103-doer.s3EJNN` run
directory, Go/fuzz caches, compiled test executable and raw temporary logs were
removed after measurements were saved. The initial shared `/tmp/T-0103-go-cache`
and the parent's caches/harness were not removed. There are no replacement-doer
temporary directories or background processes left. No real data/backups/CA
were inspected, and no push, merge, runtime activation or later-task work ran.

<!-- wf: commits=abe43cc left=none tests=agent:26/0,server:26/0,vet:pass,build:pass,fuzz:6/0 blocked=no -->
