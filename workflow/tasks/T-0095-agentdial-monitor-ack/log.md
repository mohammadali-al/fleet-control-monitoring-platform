## 2026-11-30 — T-0095 implementation and self-check

- Confirmed the brief: DialingMonitor.handle lacked TypeMonDataAck, and onConnect lacked the flusher reconnect notification.
- Mirrored Monitor.handle's ack decoding, malformed-payload warning, and HandleAck dispatch. Added Reconnected to the connect callback so the oldest unacked batch is promptly resent.
- Added regression coverage for matching acks advancing through consecutive batches, malformed acks retaining the batch and logging a warning, and byte-identical resend after an actual mTLS reconnect followed by successful acknowledgement.
- Checks passed: gofmt -l . (no output), go vet ./..., go build ./..., scripts/test.sh server, and the targeted TestDialingMonitor tests. The initial sandboxed targeted run could not bind its loopback socket; rerunning with local socket access passed. The server group also ran with local socket access against isolated fixtures.
- Implementation commit: a2e56ccfbee90eb59243d540ed2d21b5e4a5e6a4. Only the declared Go files and this task's log changed. No task state or supervisor-owned files changed; no background processes or temporary directories remain from this work.

<!-- wf: commits=a2e56ccfbee90eb59243d540ed2d21b5e4a5e6a4 left=- tests=server:pass blocked=no -->
