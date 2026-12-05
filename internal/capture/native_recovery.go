package capture

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/config"
	f "github.com/mohammadali-al/fleet-control-monitoring-platform/internal/evidenceformat"
	st "github.com/mohammadali-al/fleet-control-monitoring-platform/internal/evidencestore"
)

func required[T any](v f.Fields, k uint32) (T, error) {
	r, e := f.Get[T](v, k)
	if e == nil && (!r.Present || r.Null) {
		e = f.Corrupt
	}
	return r.Value, e
}
func loadNativeJournal(dir, machine, path string, log *slog.Logger) (*nativeSession, error) {
	h, e := st.OpenRegular(path)
	if e != nil {
		return nil, e
	}
	b, e := io.ReadAll(io.LimitReader(h, journalLimit+1))
	h.Close()
	if e != nil {
		return nil, e
	}
	if len(b) > journalLimit {
		return nil, f.LimitExceeded
	}
	v, e := f.DecodeFields(b)
	if e != nil {
		return nil, e
	}
	version, e := required[uint64](v, 1)
	if e != nil || version != 1 {
		return nil, f.UnsupportedVersion
	}
	m, e := required[string](v, 2)
	if e != nil || m != machine {
		return nil, f.Corrupt
	}
	identity, e := required[f.Fields](v, 3)
	if e != nil {
		return nil, e
	}
	id, e := required[string](identity, 2)
	if e != nil || id == "" || len(id) > 4096 || filepath.Base(path) != f.SessionFilename(id) {
		return nil, f.Corrupt
	}
	store, e := st.Open(dir, machine, f.WorkerManifest)
	if e != nil {
		return nil, e
	}
	n := &nativeSession{dir: store.Root, machine: machine, id: id, identity: identity, journal: path, store: store, now: time.Now, log: log}
	// Every field is type checked before its allocation/configuration reaches a writer.
	refs, e := f.Get[[]f.Fields](v, 4)
	if e != nil || !refs.Present || len(refs.Value) > referenceLimit {
		return nil, f.Corrupt
	}
	n.refs = refs.Value
	for i, r := range n.refs {
		ord, e := required[uint64](r, 1)
		if e != nil || ord != uint64(i) {
			return nil, f.Corrupt
		}
		for _, k := range []uint32{2, 3} {
			d, e := required[[]byte](r, k)
			if e != nil || len(d) != 32 {
				return nil, f.Corrupt
			}
		}
	}
	p, e := required[f.Fields](v, 5)
	if e != nil {
		return nil, e
	}
	level, e := required[int](p, 1)
	if e != nil {
		return nil, e
	}
	block, e := required[int](p, 2)
	if e != nil {
		return nil, e
	}
	max, e := required[int64](p, 3)
	if e != nil {
		return nil, e
	}
	age, e := required[int64](p, 4)
	if e != nil {
		return nil, e
	}
	trim, e := required[int](p, 5)
	if e != nil {
		return nil, e
	}
	warn, e := required[int](p, 6)
	if e != nil {
		return nil, e
	}
	pause, e := required[int](p, 7)
	if e != nil {
		return nil, e
	}
	scratch, e := required[int64](p, 8)
	if e != nil {
		return nil, e
	}
	n.cfg = Config{DataDir: filepath.Dir(filepath.Dir(dir)), Machine: machine, TrimThreshold: trim, Storage: config.StorageConfig{StorageFormat: "fev1", CompressionLevel: level, BlockTargetBytes: block, ScratchBudgetBytes: scratch}, Segment: SegmentConfig{MaxBytes: max, MaxAge: time.Duration(age), DiskWarnPercent: warn, DiskPausePercent: pause}}
	c := config.CaptureConfig{StorageConfig: n.cfg.Storage, TrimThresholdBytes: trim, SegmentMaxBytes: max, SegmentMaxAgeSeconds: int(time.Duration(age) / time.Second), DiskWarnPercent: warn, DiskPausePercent: pause}
	if e = c.Validate(); e != nil {
		return nil, e
	}
	n.cfg.Storage = n.cfg.Storage.Defaults()
	if n.tail, e = required[string](v, 6); e != nil {
		return nil, e
	}
	if n.tail != "" && !st.Safe(n.tail) {
		return nil, f.Corrupt
	}
	d, e := required[[]byte](v, 7)
	if e != nil || len(d) != 32 {
		return nil, f.Corrupt
	}
	copy(n.tailID[:], d)
	intent, e := f.Get[f.Fields](v, 8)
	if e != nil || !intent.Present {
		return nil, f.Corrupt
	}
	if !intent.Null {
		n.intent = intent.Value
	}
	if n.final, e = required[bool](v, 9); e != nil {
		return nil, e
	}
	if n.generation, e = required[uint64](v, 10); e != nil {
		return nil, e
	}
	if n.committed, e = required[uint64](v, 11); e != nil {
		return nil, e
	}
	loss, e := required[f.Fields](v, 12)
	if e != nil {
		return nil, e
	}
	for k, dst := range map[uint32]*uint64{1: &n.loss.Queue, 2: &n.loss.Kernel, 3: &n.loss.Disk, 4: &n.loss.Write, 7: &n.loss.Recovery} {
		if *dst, e = required[uint64](loss, k); e != nil {
			return nil, e
		}
	}
	if n.loss.Unknown, e = required[bool](loss, 5); e != nil {
		return nil, e
	}
	if n.loss.Unavailable, e = required[bool](loss, 6); e != nil {
		return nil, e
	}
	end, e := f.Get[f.Timestamp](v, 13)
	if e != nil || !end.Present {
		return nil, f.Corrupt
	}
	if !end.Null {
		n.end = &end.Value
	}
	if n.recoveryTail, e = required[string](v, 14); e != nil {
		return nil, e
	}
	rd, e := required[[]byte](v, 15)
	if e != nil || len(rd) != 32 {
		return nil, f.Corrupt
	}
	copy(n.recoveryID[:], rd)
	if n.recoveryTail != "" && !st.Safe(n.recoveryTail) {
		return nil, f.Corrupt
	}
	doc, e := n.document()
	if e != nil {
		return nil, e
	}
	if e = doc.Bind(machine); e != nil {
		return nil, e
	}
	return n, nil
}

// RecoverNative handles only our journals and their explicitly named tails.
// Finalized evidence is never enumerated or packet-decoded here. A failure is
// returned to the worker, which suppresses offers until a later recovery retry.
func RecoverNative(ctx context.Context, dir, machine string, resources *Resources, log *slog.Logger) error {
	root := filepath.Join(dir, nativeDir)
	handle, e := os.Open(root)
	if os.IsNotExist(e) {
		return nil
	}
	if e != nil {
		return e
	}
	if e = st.NoSymlinks(root); e != nil {
		return e
	}
	if log == nil {
		log = slog.Default()
	}
	if resources == nil {
		resources = NewResources()
	}
	defer handle.Close()
	for {
		entries, readErr := handle.ReadDir(128)
		if readErr != nil && readErr != io.EOF {
			return readErr
		}
		for _, ent := range entries {
			if e = ctx.Err(); e != nil {
				return e
			}
			if ent.IsDir() || !strings.HasPrefix(ent.Name(), "session-") || !strings.HasSuffix(ent.Name(), ".cbor") {
				continue
			}
			n, e := loadNativeJournal(dir, machine, filepath.Join(root, ent.Name()), log)
			if e != nil {
				return fmt.Errorf("capture: recover %s: %w", ent.Name(), e)
			}
			_, release, e := resources.acquire(n.cfg.Storage, 0)
			if e != nil {
				return e
			}
			n.ctx = ctx
			e = n.recover()
			n.closeFiles()
			release()
			if e != nil {
				return fmt.Errorf("capture: recover %s: %w", ent.Name(), e)
			}
		}
		if readErr == io.EOF {
			break
		}
	}
	// These are codec-owned scratch and atomic staging, never retained evidence.
	cleanup, e := os.Open(root)
	if e != nil {
		return e
	}
	defer cleanup.Close()
	for {
		entries, readErr := cleanup.ReadDir(128)
		if readErr != nil && readErr != io.EOF {
			return readErr
		}
		for _, ent := range entries {
			if !ent.IsDir() && (strings.HasPrefix(ent.Name(), ".index-") || strings.HasPrefix(ent.Name(), ".native-meta-") || strings.HasSuffix(ent.Name(), ".publish")) {
				if e = os.Remove(filepath.Join(root, ent.Name())); e != nil {
					return e
				}
			}
		}
		if readErr == io.EOF {
			break
		}
	}
	return st.SyncDir(root)
}
func (n *nativeSession) recover() error {
	if e := n.context().Err(); e != nil {
		return e
	}
	n.recovering = true
	if e := n.diskGuard(); e != nil {
		return e
	}
	if e := n.validateClosedRefs(); e != nil {
		return e
	}
	if n.intent != nil {
		if e := n.replay(); e != nil {
			return e
		}
	}
	if n.final {
		if e := n.publishSession(); e != nil {
			return e
		}
		if e := os.Remove(n.journal); e != nil {
			return e
		}
		return st.SyncDir(filepath.Dir(n.journal))
	}
	if n.tail != "" {
		if e := n.recoverTail(); e != nil {
			return e
		}
	}
	n.loss.Unknown = true
	n.generation++
	// Session end is absent unless an orderly stop durably observed one.
	n.final = true
	if e := n.save(); e != nil {
		return e
	}
	if e := n.publishSession(); e != nil {
		return e
	}
	if e := os.Remove(n.journal); e != nil {
		return e
	}
	return st.SyncDir(filepath.Dir(n.journal))
}
func (n *nativeSession) recoverTail() error {
	sourceTail, sourceID := n.tail, n.tailID
	reuse := n.recoveryTail != ""
	if reuse {
		sourceTail = n.recoveryTail
		sourceID = n.recoveryID
	}
	path := filepath.Join(n.dir, nativeDir, sourceTail)
	h, e := st.OpenRegular(path)
	if os.IsNotExist(e) {
		n.tail = ""
		n.tailID = f.Digest{}
		n.loss.Unknown = true
		return n.save()
	}
	if e != nil {
		return e
	}
	defer h.Close()
	info, e := h.Stat()
	if e != nil {
		return e
	}
	if sourceTail != fmt.Sprintf("seg-%x.part", sourceID) {
		return f.Corrupt
	}
	if info.Size() >= f.HeaderSize {
		p, e := f.NewPacketReader(n.context(), h, n.limits(), n.scratch())
		if e != nil {
			return e
		}
		headerID := p.Header.LogicalID
		p.Close()
		if headerID != sourceID {
			return f.Corrupt
		}
		if _, e = h.Seek(0, 0); e != nil {
			return e
		}
	}
	// A completed footer/index needs opaque validation and exact replay, no decode.
	meta, e := f.OpenMetadata(n.context(), h, info.Size(), n.limits(), n.scratch())
	if e == nil && !reuse {
		if meta.Header.LogicalID != sourceID {
			return f.Corrupt
		}
		hash := sha256.New()
		if _, e = h.Seek(0, 0); e != nil {
			return e
		}
		if _, e = io.CopyBuffer(hash, nativeContextReader{n.context(), h}, make([]byte, 64<<10)); e != nil {
			return e
		}
		o := st.Object{Kind: 1, Format: 2, ID: st.Hex(n.tailID), SHA256: fmt.Sprintf("%x", hash.Sum(nil)), Bytes: uint64(info.Size()), File: fmt.Sprintf("seg-%x.fev", n.tailID)}
		row, e := n.entry(path, o)
		if e != nil {
			return e
		}
		n.intent = row
		n.generation++
		if e = n.save(); e != nil {
			return e
		}
		return n.replay()
	}
	if info.Size() < f.HeaderSize {
		n.loss.Unknown = true
		n.tail = ""
		n.tailID = f.Digest{}
		n.recoveryTail = ""
		n.recoveryID = f.Digest{}
		return n.save()
	}
	// Recovery output gets a new identity; original partial bytes remain untouched.
	n.recoveryTail = sourceTail
	n.recoveryID = sourceID
	if _, e = h.Seek(0, 0); e != nil {
		return e
	}
	if e = n.diskGuard(); e != nil {
		return e
	}
	if reuse {
		// Reuse only the derived path/ID durably owned by this journal. It cannot
		// have been published without a durable intent (replayed above).
		if n.tail == sourceTail || n.tail != fmt.Sprintf("seg-%x.part", n.tailID) {
			return f.Corrupt
		}
		output := filepath.Join(n.dir, nativeDir, n.tail)
		if h, e := st.OpenRegular(output); e == nil {
			info, e := h.Stat()
			if e != nil {
				h.Close()
				return e
			}
			if info.Size() >= f.HeaderSize {
				p, e := f.NewPacketReader(n.context(), h, n.limits(), n.scratch())
				if e != nil {
					h.Close()
					return e
				}
				id := p.Header.LogicalID
				p.Close()
				if id != n.tailID {
					h.Close()
					return f.Corrupt
				}
			}
			h.Close()
		} else if !os.IsNotExist(e) {
			return e
		}
		if e = n.openFile(os.O_CREATE | os.O_TRUNC | os.O_RDWR); e != nil {
			return e
		}
	} else if e = n.open(); e != nil {
		return e
	}
	n.loss.Unknown = true
	result, e := f.RecoverBlocks(n.context(), h, n.limits(), n.scratch(), func(r f.Record) error {
		if e := n.diskGuard(); e != nil {
			return e
		}
		if e := n.point("recovery-record"); e != nil {
			return e
		}
		if e := n.writer.Append(r); e != nil {
			return e
		}
		n.accepted++
		return nil
	})
	if e != nil {
		n.closeFiles()
		return e
	}
	if result.TailError != nil {
		n.log.Warn("capture: unfinished tail recovered with unknown loss", "session", n.id, "records", result.Records, "err", result.TailError)
	}
	if result.Records == 0 {
		n.closeFiles()
		n.tail = ""
		n.tailID = f.Digest{}
		n.recoveryTail = ""
		n.recoveryID = f.Digest{}
		return n.save()
	}
	if e = n.roll(); e != nil {
		return e
	}
	return nil
}

// Opaque hashing remains cancelable without opening a packet decoder.
type nativeContextReader struct {
	ctx context.Context
	r   io.Reader
}

func (r nativeContextReader) Read(b []byte) (int, error) {
	if e := r.ctx.Err(); e != nil {
		return 0, e
	}
	return r.r.Read(b)
}

func (n *nativeSession) validateClosedRefs() error {
	candidate := *n
	if n.intent != nil {
		object, e := st.EntryObject(n.intent)
		if e != nil {
			return e
		}
		candidate.refs = nil
		for _, ref := range n.refs {
			logical, e := f.Get[[]byte](ref, 3)
			if e != nil {
				return e
			}
			if st.Hex(bytesDigest(logical.Value)) == object.ID {
				count, e := f.Get[uint64](n.intent, 5)
				if e != nil || count.Value > candidate.committed {
					return f.Corrupt
				}
				candidate.committed -= count.Value
				continue
			}
			candidate.refs = append(candidate.refs, ref)
		}
	}
	doc, e := candidate.document()
	if e != nil {
		return e
	}
	return n.store.ValidateWorkerNativeSession(n.context(), doc)
}
