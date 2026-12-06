# T-0116 log

## Phase 1 - sample + review-1 (claude)
Built `workflow/design/samples/T-0116-overlay-group-by-shot.html` from the real Monitor live-chart markup and stylesheets
(mirrors T-0113's sample). It shows one overlay bar per shot (earliest start to latest end), a hatched running tail,
faint per-machine end-ticks, an empty-shot legacy bar kept separate, a one-machine shot unchanged, and the hover
tooltip with per-machine breakdown capped at 5 + "+N more" (plus static copies of three variants). New CSS lives only
in the sample's proposed block. Verified rendering with headless Chrome. Wrote `review-1.md`. Brief facts checked
against `MonitorPage.jsx:596-650` and `.ovl__mark` CSS; they match. Phase 2 not started; no `web/src` or CSS or bundle edits.
STOP for sample approval.

<!-- wf: commits=1accb6a left=- tests=none blocked=no -->
