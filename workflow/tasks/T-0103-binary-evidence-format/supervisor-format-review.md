# T-0103 supervisor format review

2026-12-02. Reviewed the isolated doer's `review-1.md` before implementation or golden bytes.
Accepted draft SHA-256: `75a5ab5844d2612dfc0521a8a78e9a6973caa342e6c06c3be536c2f3c4cc1264`.
Accepted container 1.0, independent schema versions, stable numeric registries, explicit presence,
bounded CBOR/Zstd frames and paginated binary metadata/session documents.

The contract retains current record/session fields and original legacy root ordering. Metadata
uses a separate ReaderAt path; it does not decompress packet blocks. Exact flow unions use bounded
merge construction; one-second bins explicitly cannot answer arbitrary finer Monitor windows.
That availability limitation must remain visible when T-0106 later consumes the index.

Dependency choice: fxamacker/cbor v2.9.6 and encoder-only klauspost/compress v1.18.4 retain Go 1.23.
The old upstream decoder is not reachable; the private decoder copies the Go go1.26.8 standard
library with its BSD license and per-file provenance. Reject oversized windows/dictionaries/
concatenated or malformed frames before bounded decoding. The upstream module advisory remains
visible to module scanners; do not describe the old module as vulnerability-free.

Implementation may proceed within the brief. Acceptance still requires actual Go 1.23 builds,
hostile parser/length/window tests, source provenance verification, lossless legacy round-trips,
golden determinism, metadata-only access tracing, benchmarks and regression/build checks.
No new format is enabled in running capture, transport, archive, panel or deployment by T-0103.

Official Go 1.23.8 container is available for independent compatibility checks; direct toolchain
download failed at the module proxy/distribution endpoint. No production data was accessed.
