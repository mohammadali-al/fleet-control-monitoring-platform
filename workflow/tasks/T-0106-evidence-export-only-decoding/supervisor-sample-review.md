# T-0106 sample direction

2026-12-04. Supervisor prepared and rendered
`workflow/design/samples/T-0106-evidence-metadata.html` using the existing local
Fleet fonts/tokens/base/components/live styles, with synthetic metadata only.
Headless Chrome rendered the session table, details card and export actions;
the screenshot was visually inspected. No production service or data was opened.

Approved interaction direction for the later doer sample/contract: keep the
Sessions / Sync (pull) / Export tabs, filters and manual pull. Selecting a session
shows metadata and preselects explicit export, without a records endpoint request.
Represent indexed counts, unavailable legacy counts and actual zero-packet
sessions distinctly. Command metadata comes from durable records, not only
in-memory history. Unknown dropped/completeness values remain unknown.

Remove the ordinary packet table/decoded source-address list; packet details are
available through explicit export. Preserve PCAPNG/CSV/JSON choices and captured
prefix semantics. Do not label metadata reads as fresh packet-hash verification.
Monitor keeps its existing charts but renders unavailable interval counts as
unavailable, even when the all-time session total is known. No zero coercion.

This approves the sample direction, not unimplemented backend/API behavior. When
T-0106 starts, its doer still writes review-1.md against final predecessor APIs,
links this sample, and obtains supervisor approval before frontend coding. The
final application needs browser checks for route/filter/pull/export behavior and
absence of ordinary packet-decoder calls. There is no existing check-app runner;
record the actual headless browser smoke method rather than claiming that tool ran.
