# T-0104 contract approval

2026-12-04. Approved isolated doer's pre-code contract: FEVC v1 bounded typed
binary chunks, independently negotiated axes, per-connection/request binding,
bounded queues/control dispatch, neutral evidencestore APIs and physical-byte
verification without packet decoding. Object-before-session-before-manifest
durability and independently retried zero/late session metadata are required.
Mixed legacy inventory and additive backup history remain explicit and unchanged.

Refinements approved for implementation:

- Hash a stable open source object once per transfer, not once per requested
  chunk. Bound active descriptors and detect changed sources; repeated full-file
  scans per 256 KiB range would create quadratic I/O. Receiver verifies full bytes.
- Bind session generation/finalization state to durable hashed binary metadata,
  not only a transient control offer. Restart/backup must preserve ordering and
  same-generation conflicts. Do not invent completion from missing legacy clocks.
- Compression capability identifies the Zstd codec/framing, not encoder level 1;
  later allowed levels retain the same interoperable format.
- Preserve supported optional raw CBOR values/page extensions. Unknown critical
  features/page kinds fail without rewriting or dropping evidence.
- Keep explicit source-declared legacy totals/single-session membership when
  metadata supplies them; absent attribution or precision stays unknown. No
  packet scan fallback at receipt. Queue overflow/timeouts release owned state
  and retain retryable source objects without blocking unrelated control work.

The doer may proceed through the full task/checks/commits. Existing-file scope
expansion still needs supervisor audit; no capture writer, conversion, live host,
trial merge, merge or push is approved.

## Migration ownership refinement

2026-12-04. Native logical identity/replay/conflict handling remains T-0104. Raw source
documents and provenance must survive opaque transfer. Final legacy-versus-converted
representation selection moves explicitly to T-0107, whose converter defines the actual
one-to-many part receipts; T-0108 must exercise old-agent reoffers and partial mappings.
This avoids inventing a one-to-one coverage shortcut before the converter exists. T-0104
review does not claim that migration integration has passed, and activation remains gated.
