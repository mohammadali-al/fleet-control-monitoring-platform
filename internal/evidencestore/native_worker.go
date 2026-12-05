package evidencestore

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	f "github.com/mohammadali-al/fleet-control-monitoring-platform/internal/evidenceformat"
)

// Worker-native receipts are local verification authority, not network input or
// a second manifest. They bind already-verified immutable acquisition bytes to
// the durable manifest entry and filesystem identity. Copying/restoring/replacing
// objects invalidates the stat stamp; no automatic packet scan repairs it.
const workerReceiptDir = ".native-receipts"
const workerReceiptMax = 512 << 10

var ErrNativeReceipt = errors.New("evidence store: local native cache requires explicit revalidation: receipt missing or changed")

func workerStatFields(info os.FileInfo, dev, ino uint64, sec, nano int64) (f.Fields, error) {
	t, e := f.FromTime(info.ModTime())
	if e != nil {
		return nil, e
	}
	return f.NewFields(map[uint32]any{1: dev, 2: ino, 3: info.Size(), 4: t, 5: sec, 6: nano, 7: uint64(info.Mode())})
}
func sameFields(a, b f.Fields) bool {
	aa, e := f.EncodeFields(a)
	if e != nil {
		return false
	}
	bb, e := f.EncodeFields(b)
	return e == nil && bytes.Equal(aa, bb)
}
func (s *Store) workerReceiptPath(o Object) (string, error) {
	if s.Kind != f.WorkerManifest || o.Kind != 1 || o.Format != 2 || o.File != "seg-"+o.ID+".fev" {
		return "", f.UnsupportedFeature
	}
	if e := o.Validate(); e != nil {
		return "", e
	}
	return s.Path(workerReceiptDir + "/" + o.ID + "-" + o.SHA256 + ".cbor")
}

// readWorkerReceipt reads only small owned metadata and stats the packet file.
// It intentionally has no packet reader/opaque hash fallback.
func (s *Store) readWorkerReceipt(ctx context.Context, o Object) (f.Fields, error) {
	if e := ctx.Err(); e != nil {
		return nil, e
	}
	p, e := s.workerReceiptPath(o)
	if e != nil {
		return nil, e
	}
	h, e := OpenRegular(p)
	if e != nil {
		return nil, e
	}
	b, e := io.ReadAll(io.LimitReader(h, workerReceiptMax+1))
	h.Close()
	if e != nil {
		return nil, e
	}
	if len(b) > workerReceiptMax {
		return nil, ErrLimit
	}
	receipt, e := f.DecodeFields(b)
	if e != nil {
		return nil, e
	}
	version, e := field[uint64](receipt, 1)
	if e != nil || version != 1 {
		return nil, f.UnsupportedVersion
	}
	machine, e := field[string](receipt, 2)
	if e != nil || machine != s.Machine {
		return nil, ErrNativeReceipt
	}
	row, e := field[f.Fields](receipt, 3)
	if e != nil {
		return nil, e
	}
	got, e := EntryObject(row)
	if e != nil || got != o {
		return nil, ErrNativeReceipt
	}
	old, e := field[f.Fields](receipt, 4)
	if e != nil {
		return nil, e
	}
	path, e := s.Path(o.File)
	if e != nil {
		return nil, e
	}
	info, e := os.Stat(path)
	if e != nil {
		return nil, e
	}
	if !info.Mode().IsRegular() || uint64(info.Size()) != o.Bytes {
		return nil, ErrNativeReceipt
	}
	stamp, e := workerNativeStat(info)
	if e != nil || !sameFields(old, stamp) {
		return nil, ErrNativeReceipt
	}
	return row, nil
}

// CommitWorkerNativeObject is ONLY for a local capture journal's pending object.
// New/missing-receipt pending bytes take the normal full physical verification.
// Receipt replay repairs only a matching native machine entry, without reopening
// old packet bodies. Protocol/archive callers must use CommitObject instead.
func (s *Store) CommitWorkerNativeObject(ctx context.Context, o Object, part string, row f.Fields) error {
	if _, e := s.workerReceiptPath(o); e != nil {
		return e
	}
	indexHash, e := field[[]byte](row, 16)
	if e != nil || len(indexHash) != 32 {
		return f.Corrupt
	}
	cached, e := s.readWorkerReceipt(ctx, o)
	if e == nil {
		if !sameFields(cached, row) {
			return ErrConflict
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		d, e := s.manifest(ctx)
		if e != nil {
			return e
		}
		found := false
		if e = d.Rows(2, func(r f.Fields) error {
			got, e := EntryObject(r)
			if e != nil {
				return nil
			}
			if got.ID == o.ID {
				if got != o || !sameFields(r, cached) {
					return ErrConflict
				}
				found = true
			}
			return nil
		}); e != nil {
			return e
		}
		if found {
			return nil
		}
		if e = appendRow(d, 2, cached); e != nil {
			return e
		}
		return s.writeManifest(ctx, d)
	}
	if !os.IsNotExist(e) {
		return errors.Join(ErrNativeReceipt, e)
	}
	// Bind the descriptor before normal publication; rename may update ctime but
	// cannot replace inode/content/mtime without failing this acquisition check.
	before, e := OpenRegular(part)
	if e != nil {
		return e
	}
	prior, e := before.Stat()
	before.Close()
	if e != nil {
		return e
	}
	if e = s.CommitObject(ctx, o, part, row); e != nil {
		return e
	}
	p, e := s.Path(o.File)
	if e != nil {
		return e
	}
	h, e := OpenRegular(p)
	if e != nil {
		return e
	}
	defer h.Close()
	info, e := h.Stat()
	if e != nil {
		return e
	}
	if !os.SameFile(prior, info) || prior.Size() != info.Size() || !prior.ModTime().Equal(info.ModTime()) {
		return ErrNativeReceipt
	}
	m, e := f.OpenMetadata(ctx, h, int64(o.Bytes), f.Limits{}, Scratch(s.Root))
	if e != nil {
		return e
	}
	if Hex(m.Header.LogicalID) != o.ID {
		return f.Corrupt
	}
	machine, e := field[string](m.Root, 2)
	if e != nil || machine != s.Machine {
		return f.Corrupt
	}
	policy, e := field[f.Fields](m.Root, 12)
	if e != nil {
		return e
	}
	mode, e := field[uint64](policy, 1)
	if e != nil || mode != 1 {
		return f.UnsupportedFeature
	}
	known, e := field[bool](policy, 6)
	if e != nil || !known {
		return f.UnsupportedFeature
	}
	session, e := field[string](row, 1)
	if e != nil || session == "" {
		return f.Corrupt
	}
	expected, e := field[uint64](row, 5)
	if e != nil {
		return e
	}
	it, e := m.Iterate(ctx, 2)
	if e != nil {
		return e
	}
	members := 0
	for {
		member, e := it.Next()
		if e == io.EOF {
			break
		}
		if e != nil {
			return e
		}
		id, e := field[string](member, 1)
		if e != nil || id != session {
			return ErrConflict
		}
		state, e := field[uint64](member, 2)
		if e != nil || state != 3 {
			return ErrConflict
		}
		n, e := field[uint64](member, 3)
		if e != nil || n != expected {
			return ErrConflict
		}
		members++
	}
	if members != 1 {
		return ErrConflict
	}
	if e = bindEntry(h, o, row, m); e != nil {
		return e
	}
	stamp, e := workerNativeStat(info)
	if e != nil {
		return e
	}
	receipt, e := f.NewFields(map[uint32]any{1: uint64(1), 2: s.Machine, 3: row, 4: stamp})
	if e != nil {
		return e
	}
	data, e := f.EncodeFields(receipt)
	if e != nil {
		return e
	}
	if len(data) > workerReceiptMax {
		return ErrLimit
	}
	receiptPath, e := s.workerReceiptPath(o)
	if e != nil {
		return e
	}
	if e = os.MkdirAll(filepath.Dir(receiptPath), 0750); e != nil {
		return e
	}
	if e = SyncDir(s.Root); e != nil {
		return e
	}
	return Atomic(ctx, receiptPath, func(w io.Writer) error { _, e := w.Write(data); return e })
}

// CommitWorkerNativeSession shares generation/conflict/atomic publication with
// CommitSession. ONLY its local dependency validation differs. It accepts no
// flag from a wire object, and refuses archive/unversioned/legacy publication.
func (s *Store) CommitWorkerNativeSession(ctx context.Context, o Object, part string) error {
	if s.Kind != f.WorkerManifest || !o.Versioned {
		return f.UnsupportedFeature
	}
	return s.commitSession(ctx, o, part, s.workerNativeDependencies)
}
func (s *Store) workerNativeDependencies(ctx context.Context, d *Document) error {
	if s.Kind != f.WorkerManifest || d.Kind != f.SessionDocument {
		return f.UnsupportedFeature
	}
	state, e := field[f.Fields](d.Identity, NativeSessionState)
	if e != nil || len(state) != 2 {
		return f.UnsupportedFeature
	}
	generation, e := field[uint64](state, 1)
	if e != nil {
		return e
	}
	if _, e = field[bool](state, 2); e != nil {
		return e
	}
	declared, e := field[uint64](d.Identity, 24)
	if e != nil || generation != declared {
		return f.Corrupt
	}
	if e = d.Bind(s.Machine); e != nil {
		return e
	}
	algorithm, e := field[uint64](d.Identity, 22)
	if e != nil || algorithm != 1 {
		return f.UnsupportedFeature
	}
	session, e := field[string](d.Identity, 2)
	if e != nil {
		return e
	}
	refs, e := SessionReferences(d)
	if e != nil {
		return e
	}
	want, e := digest(d.Identity, 18)
	if e != nil {
		return e
	}
	root, e := rootHash(refs)
	if e != nil || want != root {
		return f.Corrupt
	}
	needed := map[string]bool{}
	for _, ref := range refs {
		needed[ref] = true
	}
	index, e := s.manifest(ctx)
	if e != nil {
		return e
	}
	byHash := map[string]f.Fields{}
	if e = index.Rows(2, func(row f.Fields) error {
		o, e := EntryObject(row)
		if e != nil || !needed[o.SHA256] {
			return nil
		}
		if old, ok := byHash[o.SHA256]; ok && !sameFields(old, row) {
			return ErrConflict
		}
		byHash[o.SHA256] = row
		return nil
	}); e != nil {
		return e
	}
	cached := map[string]f.Fields{}
	var count uint64
	for _, sum := range refs {
		if e = ctx.Err(); e != nil {
			return e
		}
		row, ok := byHash[sum]
		if !ok {
			return ErrDependencies
		}
		object, e := EntryObject(row)
		if e != nil {
			return e
		}
		receipt, ok := cached[sum]
		if !ok {
			receipt, e = s.readWorkerReceipt(ctx, object)
			if e != nil {
				return errors.Join(ErrNativeReceipt, e)
			}
			cached[sum] = receipt
		}
		if !sameFields(row, receipt) {
			return ErrNativeReceipt
		}
		id, e := field[string](row, 1)
		if e != nil || id != session {
			return ErrConflict
		}
		n, e := field[uint64](row, 5)
		if e != nil || n > ^uint64(0)-count {
			return f.Corrupt
		}
		count += n
	}
	ordinal := uint64(0)
	if e = d.Rows(3, func(r f.Fields) error {
		ord, e := field[uint64](r, 1)
		if e != nil || ord != ordinal {
			return f.Corrupt
		}
		sum, e := digest(r, 2)
		if e != nil {
			return e
		}
		logical, e := digest(r, 3)
		if e != nil {
			return e
		}
		expected, e := EntryObject(byHash[sum])
		if e != nil || logical != expected.ID {
			return fmt.Errorf("%w: native reference identity", ErrConflict)
		}
		ordinal++
		return nil
	}); e != nil {
		return e
	}
	records, e := field[uint64](d.Identity, 15)
	if e != nil || records != count {
		return f.Corrupt
	}
	return nil
}

// ValidateWorkerNativeSession performs metadata/cache preflight without writes.
// This is also used before changing a recovery journal's publication state.
func (s *Store) ValidateWorkerNativeSession(ctx context.Context, d *Document) error {
	if s.Kind != f.WorkerManifest {
		return f.UnsupportedFeature
	}
	if _, e := d.Write(ctx, io.Discard); e != nil {
		return e
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.workerNativeDependencies(ctx, d)
}
