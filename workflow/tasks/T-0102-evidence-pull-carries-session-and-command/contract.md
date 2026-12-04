# T-0102 approved contract

Approved 2026-12-04 with refinements recorded in the supervisor's root-copy
`supervisor-contract-review.md`. Implementation proceeds within touches/new files.

- `ManifestMsg.Sessions []capture.SessionManifest` is additive JSON
  `sessions,omitempty`; omitted/null means unknown provenance. Old peers keep
  their segment exchange. Explicit pulls enumerate finalized `session-*.json`
  independently of segments, including zero-packet and already-synced sessions.
  Idle metadata acknowledgment/retry and binary writers remain T-0104 work.
- Bounds: 3 MiB manifest payload, 1024 session records, 256 KiB per session,
  2048 ordered hashes per session, 4096 bytes per session ID. Check payload size
  before JSON decoding and bounded-read local metadata files. Invalid/oversize
  offers fail explicitly; never truncate hashes, silently omit records, or
  advertise partial metadata as complete. No pagination in this task.
- The authenticated channel's configured machine is authoritative; reject a
  different `machine` before archive writes, on pull and unsolicited offers.
  Host metadata is descriptive, not an authentication identity.
- Proposed exported archive API:
  `StoreSessionManifest(machine string, m capture.SessionManifest) error`,
  `SessionManifest(machine, sessionID string) (capture.SessionManifest, error)`,
  `ReconcileSession(machine, sessionID string) error`.
  Store the unchanged T-0100 schema under machine root with its existing hashed
  filename helper, atomic fsync/rename writes, and no pruning. Identical replay
  succeeds without changing bytes. Conflicting finalized records (including
  changed command with unchanged root) are errors and preserve the original.
  Validate schema, counts, digest encoding and root-of-ordered-hashes on intake.
  Wire and local records must explicitly include a string `command` and numeric
  `records`/`dropped`; missing/null values are rejected before normalization.
  Explicit empty commands/zero counts and nullable clock/signature fields retain
  T-0100 semantics. Old peers may still omit the entire session-record field.
- Preserve offered metadata even when segments are absent/pruned. Reconcile
  using original session hash order, never archive timestamp order; check disk
  bytes/counts with T-0100 helpers. Missing provenance/segments is incomplete,
  not verified. Log incomplete and mismatched reconciliation separately without
  deleting Tier-0 metadata or failing otherwise valid segment pulls. Malformed
  roots/metadata conflicts are logged and surfaced as sync errors.
- JSON remains an array of packet rows; add always-present nullable `command`,
  looked up by machine plus session ID. CSV appends `command` as the final
  column, preserving existing column positions. JSON uses null for unavailable
  metadata and an empty string for a known empty command. CSV uses blank for
  either. Never infer commands from packets. Per-export lookup uses a bounded
  cache, including unavailable results, avoiding a file read per packet.
  Zero-packet exports retain existing empty array/header semantics; their
  metadata is available through the archive API without reading packets.
- PCAPNG keeps RAW packets/interfaces. SHB comment contains JSON describing
  selected machine/session IDs and available commands, including explicit
  zero-packet session selection. Bound the comment to 60 KiB (pcapng option
  limit); omit commands first, and fail explicitly if IDs cannot fit. A broad
  selection identifies indexed segment sessions, scoped by machine; unknown
  membership is explicitly marked incomplete. Overflow fails before packet
  writes. Explicit zero-record sessions retain their SHB metadata.
- Existing HTTP route/auth/query/status behavior stays; export changes above
  are additive fields/options. Local runnable fixture requests will document
  JSON/CSV/PCAPNG; Go export and synthetic mTLS tests are authoritative. No
  Postman initialization, account binding, external discovery or remote writes.

Reconciliation hashes indexed archive paths in place. A new capture helper
shares T-0100's private metadata/root implementation; no packet copies or new
packet decoding are used for counts/root validation. Identical replay preserves
the prior bytes and all precision/fields. An additive manifest `error` field
lets current peers report malformed/oversize local offers immediately rather
than silently dropping metadata; older peers ignore this field.
