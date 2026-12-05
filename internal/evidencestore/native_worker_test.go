package evidencestore

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	f "github.com/mohammadali-al/fleet-control-monitoring-platform/internal/evidenceformat"
)

// Metadata/stat proof: a closed object's body is deliberately unreadable, while
// trusted test receipt stamps reflect the permission-only fixture change. Any
// accidental opaque Verify/open in local session publication fails on this file.
func TestWorkerNativeClosedBodiesAreNotReopened(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permission spy requires an unprivileged user")
	}
	ctx := context.Background()
	root := t.TempDir()
	s, e := Open(root, "m", 1)
	if e != nil {
		t.Fatal(e)
	}
	id, e := f.NewSegmentID(f.MachineID("m"))
	if e != nil {
		t.Fatal(e)
	}
	name := "seg-" + Hex(id) + ".fev"
	part := filepath.Join(root, "owned.part")
	h, e := os.Create(part)
	if e != nil {
		t.Fatal(e)
	}
	w, e := f.NewWriter(ctx, h, f.Header{LogicalID: id}, f.WriterOptions{}, Scratch(root))
	if e != nil {
		t.Fatal(e)
	}
	sum := f.Digest{0xe3, 0xb0, 0xc4, 0x42, 0x98, 0xfc, 0x1c, 0x14, 0x9a, 0xfb, 0xf4, 0xc8, 0x99, 0x6f, 0xb9, 0x24, 0x27, 0xae, 0x41, 0xe4, 0x64, 0x9b, 0x93, 0x4c, 0xa4, 0x95, 0x99, 0x1b, 0x78, 0x52, 0xb8, 0x55}
	record, _ := f.NewFields(map[uint32]any{1: "s", 2: f.Timestamp{Seconds: 1}, 3: uint64(2), 4: f.Endpoint("192.0.2.1:0"), 5: f.Endpoint("198.51.100.1:0"), 6: f.Flags("UDP", ""), 10: uint64(1), 11: uint64(0), 12: sum, 13: []byte{}, 14: nil})
	if e = w.Append(f.Record{Fields: record}); e != nil {
		t.Fatal(e)
	}
	policy, _ := f.NewFields(map[uint32]any{1: uint64(1), 2: uint64(4096), 3: uint64(4096), 6: true})
	result, e := w.Finalize(f.Metadata{Machine: f.Value[string]{Present: true, Value: "m"}, Completeness: 3, Policy: policy})
	h.Close()
	if e != nil {
		t.Fatal(e)
	}
	row, _ := f.NewFields(map[uint32]any{1: "s", 2: name, 3: result.SHA256, 4: result.Bytes, 5: uint64(1), 6: nil, 9: uint64(1), 10: uint64(2), 12: id, 13: uint64(2), 14: []uint64{1, 0}, 15: []uint64{1, 0}, 16: result.IndexSHA256, 22: uint64(3), 24: id, 253: uint64(0)})
	o, e := EntryObject(row)
	if e != nil {
		t.Fatal(e)
	}
	if e = s.CommitWorkerNativeObject(ctx, o, part, row); e != nil {
		t.Fatal(e)
	}
	path := filepath.Join(root, name)
	if e = os.Chmod(path, 0); e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { _ = os.Chmod(path, 0640) })
	receiptPath, _ := s.workerReceiptPath(o)
	b, e := os.ReadFile(receiptPath)
	if e != nil {
		t.Fatal(e)
	}
	receipt, e := f.DecodeFields(b)
	if e != nil {
		t.Fatal(e)
	}
	info, e := os.Stat(path)
	if e != nil {
		t.Fatal(e)
	}
	stamp, e := workerNativeStat(info)
	if e != nil {
		t.Fatal(e)
	}
	receipt.Set(4, stamp)
	b, e = f.EncodeFields(receipt)
	if e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(receiptPath, b, 0640); e != nil {
		t.Fatal(e)
	}
	if _, e = os.ReadFile(path); !os.IsPermission(e) {
		t.Fatalf("body spy failed: %v", e)
	}
	digest := result.SHA256
	rootHash, e := f.SessionRoot(ctx, func() (f.Digest, error) {
		if digest == (f.Digest{}) {
			return f.Digest{}, io.EOF
		}
		d := digest
		digest = f.Digest{}
		return d, nil
	})
	if e != nil {
		t.Fatal(e)
	}
	identity, _ := f.NewFields(map[uint32]any{1: uint64(1), 2: "s", 7: "synthetic", 15: uint64(1), 16: nil, 17: map[uint32]any{1: uint64(1), 2: uint64(1)}, 18: rootHash, 21: []uint64{1, 0}, 22: uint64(1), 23: f.SessionID(f.MachineID("m"), "s"), 24: uint64(1), 25: uint64(3), NativeSessionState: map[uint32]any{1: uint64(1), 2: true}})
	first, _ := page(1, 0, []f.Fields{identity})
	ref, _ := f.NewFields(map[uint32]any{1: uint64(0), 2: result.SHA256, 3: id})
	second, _ := page(3, 1, []f.Fields{ref})
	doc := &Document{Kind: 3, Identity: identity, Pages: []f.Fields{first, second}}
	sessionPart := filepath.Join(root, "session.part")
	if e = Atomic(ctx, sessionPart, func(w io.Writer) error { _, e := doc.Write(ctx, w); return e }); e != nil {
		t.Fatal(e)
	}
	doc, e = ReadFile(ctx, sessionPart, true)
	if e != nil {
		t.Fatal(e)
	}
	session, e := SessionObject(doc)
	if e != nil {
		t.Fatal(e)
	}
	if e = s.CommitWorkerNativeSession(ctx, session, sessionPart); e != nil {
		t.Fatalf("closed body read during local publication: %v", e)
	}
	restarted, e := Open(root, "m", 1)
	if e != nil {
		t.Fatal(e)
	}
	if e = restarted.CommitWorkerNativeSession(ctx, session, sessionPart); e != nil {
		t.Fatalf("closed body read during replay: %v", e)
	}
	if e = s.CommitSession(ctx, session, sessionPart); !os.IsPermission(e) {
		t.Fatalf("default publication no longer verifies body: %v", e)
	}
	if e = os.Remove(receiptPath); e != nil {
		t.Fatal(e)
	}
	if e = s.CommitWorkerNativeSession(ctx, session, sessionPart); !errors.Is(e, ErrNativeReceipt) {
		t.Fatalf("missing receipt silently accepted: %v", e)
	}
}
