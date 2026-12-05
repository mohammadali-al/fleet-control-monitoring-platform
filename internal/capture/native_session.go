package capture

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	f "github.com/mohammadali-al/fleet-control-monitoring-platform/internal/evidenceformat"
	st "github.com/mohammadali-al/fleet-control-monitoring-platform/internal/evidencestore"
)

const nativeDir = ".native"
const lossField = uint32(1025)
const journalLimit = 1 << 20
const referenceLimit = 4096

// Native loss detail registry: exact queue, overrun notifications, disk rejects,
// write rejects, unknown total, unavailable source/admission, recovered known loss.
type nativeLoss struct {
	Queue, Kernel, Disk, Write, Recovery uint64
	Unknown, Unavailable                 bool
}

func (l nativeLoss) fields() f.Fields {
	v, _ := f.NewFields(map[uint32]any{1: l.Queue, 2: l.Kernel, 3: l.Disk, 4: l.Write, 5: l.Unknown, 6: l.Unavailable, 7: l.Recovery, 8: uint64(1)})
	return v
}
func (l nativeLoss) dropped() any {
	if l.Unknown || l.Kernel > 0 || l.Unavailable {
		return nil
	}
	return l.Queue + l.Disk + l.Write + l.Recovery
}
func (l nativeLoss) completeness() uint64 {
	if l.Unknown || l.Unavailable || l.Kernel > 0 {
		return 3
	}
	if l.Queue+l.Disk+l.Write+l.Recovery > 0 {
		return 2
	}
	return 1
}

type nativeSession struct {
	ctx                             context.Context
	recovering                      bool
	scratchPool                     *nativeScratchPool
	dir, machine, id, journal, tail string
	recoveryTail                    string
	recoveryID                      f.Digest
	identity                        f.Fields
	refs                            []f.Fields
	generation, committed           uint64
	final                           bool
	end                             *f.Timestamp
	loss                            nativeLoss
	cfg                             Config
	store                           *st.Store
	intent                          f.Fields
	tailID                          f.Digest
	file                            *os.File
	writer                          *f.Writer
	accepted                        uint64
	opened                          time.Time
	now                             func() time.Time
	fault                           func(string) error
	broken                          error
	log                             *slog.Logger
}

func (n *nativeSession) point(p string) error {
	if e := n.context().Err(); e != nil {
		return e
	}
	if n.fault != nil {
		if e := n.fault(p); e != nil {
			return fmt.Errorf("capture: %s: %w", p, e)
		}
	}
	return nil
}
func newNativeSession(c *Controller, id string, meta SessionMeta) (*nativeSession, error) {
	if id == "" || len(id) > 4096 {
		return nil, f.Corrupt
	}
	store, e := st.Open(c.machineDir(), c.cfg.Machine, f.WorkerManifest)
	if e != nil {
		return nil, e
	}
	root := filepath.Join(store.Root, nativeDir)
	if e = os.MkdirAll(root, 0750); e != nil {
		return nil, e
	}
	if e = st.NoSymlinks(root); e != nil {
		return nil, e
	}
	if e = st.SyncDir(store.Root); e != nil {
		return nil, e
	}
	identity, e := sessionIdentity(id, c.cfg.Machine, meta)
	if e != nil {
		return nil, e
	}
	n := &nativeSession{dir: store.Root, machine: c.cfg.Machine, id: id, identity: identity, generation: 1, cfg: c.cfg, store: store, now: time.Now, log: c.log, fault: c.nativeFault}
	n.cfg.diskCheckNative = c.CheckDisk
	n.cfg.diskNotifyNative = c.notifyDisk
	n.journal = filepath.Join(root, f.SessionFilename(id))
	if _, e = os.Lstat(n.journal); e == nil {
		return nil, st.ErrConflict
	} else if !os.IsNotExist(e) {
		return nil, e
	}
	// Do not overwrite any previously published identity, including an empty session.
	if _, e = os.Lstat(filepath.Join(store.Root, f.SessionFilename(id))); e == nil {
		return nil, st.ErrConflict
	} else if !os.IsNotExist(e) {
		return nil, e
	}
	if e = n.save(); e != nil {
		return nil, e
	}
	if e = n.publishSession(); e != nil {
		return nil, e
	}
	return n, nil
}
func sessionIdentity(id, machine string, m SessionMeta) (f.Fields, error) {
	var start any
	if !m.StartTime.IsZero() {
		t, e := f.FromTime(m.StartTime)
		if e != nil {
			return nil, e
		}
		start = t
	}
	mode := map[string]uint64{"oneshot": 1, "pty": 2, "replica": 3}[m.Mode]
	if mode == 0 {
		mode = 254
	}
	v, e := f.NewFields(map[uint32]any{1: uint64(1), 2: id, 3: m.ManeuverID, 4: m.RunID, 5: m.ItemID, 6: int64(m.Replica), 7: m.Command, 8: m.User, 9: m.Host, 10: mode, 11: start, 12: nil, 13: nil, 14: nil, 19: nil, 21: []uint64{1, 0}, 22: uint64(1), 23: f.SessionID(f.MachineID(machine), id), 27: uint64(1), 28: uint64(1), 29: true})
	if e == nil && mode == 254 {
		e = v.Set(20, m.Mode)
	}
	return v, e
}
func (n *nativeSession) policy() f.Fields {
	trim := n.cfg.TrimThreshold
	if trim == 0 {
		trim = DefaultTrimThreshold
	}
	p, _ := f.NewFields(map[uint32]any{1: uint64(1), 2: uint64(trim), 3: uint64(MaxPayloadHead), 6: true})
	return p
}
func (n *nativeSession) snapshot() (f.Fields, error) {
	c := n.cfg.Storage.Defaults()
	p, e := f.NewFields(map[uint32]any{1: uint64(c.CompressionLevel), 2: uint64(c.BlockTargetBytes), 3: n.cfg.Segment.MaxBytes, 4: int64(n.cfg.Segment.MaxAge), 5: uint64(n.cfg.TrimThreshold), 6: uint64(n.cfg.Segment.DiskWarnPercent), 7: uint64(n.cfg.Segment.DiskPausePercent), 8: c.ScratchBudgetBytes})
	if e != nil {
		return nil, e
	}
	var end any
	if n.end != nil {
		end = *n.end
	}
	v, e := f.NewFields(map[uint32]any{1: uint64(1), 2: n.machine, 3: n.identity, 4: n.refs, 5: p, 6: n.tail, 7: n.tailID, 8: n.intent, 9: n.final, 10: n.generation, 11: n.committed, 12: n.loss.fields(), 13: end, 14: n.recoveryTail, 15: n.recoveryID})
	return v, e
}
func (n *nativeSession) save() error {
	if e := n.point("journal-before"); e != nil {
		return e
	}
	snapshot, e := n.snapshot()
	if e != nil {
		return e
	}
	b, e := f.EncodeFields(snapshot)
	if e != nil {
		return e
	}
	if len(b) > journalLimit {
		return f.LimitExceeded
	}
	e = n.atomic(n.journal, func(w io.Writer) error { _, e := w.Write(b); return e })
	if e == nil {
		e = n.point("journal-after")
	}
	return e
}

// Owned journal/session staging has injectable real write/fsync/rename boundaries.
func (n *nativeSession) atomic(path string, write func(io.Writer) error) error {
	h, e := os.CreateTemp(filepath.Dir(path), ".native-meta-*.part")
	if e != nil {
		return e
	}
	defer os.Remove(h.Name())
	defer h.Close()
	if e = h.Chmod(0640); e != nil {
		return e
	}
	if e = n.point("metadata-write"); e != nil {
		return e
	}
	if e = write(h); e != nil {
		return e
	}
	if e = n.point("metadata-fsync"); e != nil {
		return e
	}
	if e = h.Sync(); e != nil {
		return e
	}
	if e = h.Close(); e != nil {
		return e
	}
	if e = n.point("metadata-rename"); e != nil {
		return e
	}
	if e = os.Rename(h.Name(), path); e != nil {
		return e
	}
	if e = n.point("metadata-dirsync"); e != nil {
		return e
	}
	return st.SyncDir(filepath.Dir(path))
}
func (n *nativeSession) document() (*st.Document, error) {
	i := 0
	root, e := f.SessionRoot(n.context(), func() (f.Digest, error) {
		if i == len(n.refs) {
			return f.Digest{}, io.EOF
		}
		v, e := f.Get[[]byte](n.refs[i], 2)
		i++
		var d f.Digest
		copy(d[:], v.Value)
		return d, e
	})
	if e != nil {
		return nil, e
	}
	identity := n.identity.Clone()
	var first any
	if len(n.refs) > 0 {
		first = uint64(1)
	}
	values := map[uint32]any{15: n.committed, 16: n.loss.dropped(), 17: map[uint32]any{1: uint64(len(n.refs)), 2: first}, 18: root, 24: n.generation, 25: n.loss.completeness(), 26: n.policy(), st.NativeSessionState: map[uint32]any{1: n.generation, 2: n.final}, lossField: n.loss.fields()}
	if n.end != nil {
		values[12] = *n.end
	}
	for k, v := range values {
		if e = identity.Set(k, v); e != nil {
			return nil, e
		}
	}
	p, e := f.NewFields(map[uint32]any{1: uint64(1), 2: uint64(0), 3: []f.Fields{identity}})
	if e != nil {
		return nil, e
	}
	d := &st.Document{Kind: f.SessionDocument, Identity: identity, Pages: []f.Fields{p}}
	for start := 0; start < len(n.refs); start += 128 {
		end := min(start+128, len(n.refs))
		p, e = f.NewFields(map[uint32]any{1: uint64(3), 2: uint64(len(d.Pages)), 3: n.refs[start:end]})
		if e != nil {
			return nil, e
		}
		d.Pages = append(d.Pages, p)
	}
	return d, nil
}
func (n *nativeSession) publishSession() error {
	if n.recovering {
		if e := n.diskGuard(); e != nil {
			return e
		}
	}
	d, e := n.document()
	if e != nil {
		return e
	}
	p := n.journal + ".publish"
	defer os.Remove(p)
	if e = n.atomic(p, func(w io.Writer) error { _, e := d.Write(n.context(), w); return e }); e != nil {
		return e
	}
	d, e = st.ReadFile(n.context(), p, true)
	if e != nil {
		return e
	}
	o, e := st.SessionObject(d)
	if e != nil {
		return e
	}
	if e = n.point("session-commit-before"); e != nil {
		return e
	}
	if e = n.store.CommitWorkerNativeSession(n.context(), o, p); e != nil {
		return e
	}
	return n.point("session-commit-after")
}
func (n *nativeSession) scratch() f.ScratchFactory {
	if n.scratchPool == nil {
		max := uint64(64 << 20)
		s := n.cfg.Storage.Defaults()
		if uint64(s.ScratchBudgetBytes) < max {
			max = uint64(s.ScratchBudgetBytes)
		}
		n.scratchPool = &nativeScratchPool{max: max, fault: func() error { return n.point("scratch-write") }}
	}
	return n.scratchPool.factory(filepath.Join(n.dir, nativeDir))
}
func (n *nativeSession) limits() f.Limits {
	s := n.cfg.Storage.Defaults()
	scratch := uint64(64 << 20)
	if uint64(s.ScratchBudgetBytes) < scratch {
		scratch = uint64(s.ScratchBudgetBytes)
	}
	return f.Limits{FileBytes: uint64(n.cfg.Segment.MaxBytes), IndexBytes: min(uint64(n.cfg.Segment.MaxBytes)/2, uint64(4<<20)), ScratchBytes: scratch, BlockTarget: s.BlockTargetBytes, SortMemory: 1 << 20}
}
func (n *nativeSession) open() error {
	if len(n.refs) >= referenceLimit {
		return st.ErrLimit
	}
	id, e := f.NewSegmentID(f.MachineID(n.machine))
	if e != nil {
		return e
	}
	n.tailID = id
	n.tail = fmt.Sprintf("seg-%x.part", id)
	if e = n.save(); e != nil {
		return e
	}
	return n.openFile(os.O_CREATE | os.O_EXCL | os.O_RDWR)
}
func (n *nativeSession) openFile(flags int) error {
	h, e := os.OpenFile(filepath.Join(n.dir, nativeDir, n.tail), flags, 0640)
	if e != nil {
		return e
	}
	n.file = h
	w, e := f.NewWriter(n.context(), nativeSink{n, h}, f.Header{LogicalID: n.tailID}, f.WriterOptions{Limits: n.limits(), CompressionLevel: n.cfg.Storage.CompressionLevel}, n.scratch())
	if e != nil {
		h.Close()
		n.file = nil
		return e
	}
	n.writer = w
	n.opened = n.now()
	n.accepted = 0
	return nil
}

type nativeSink struct {
	n *nativeSession
	w io.Writer
}

func (s nativeSink) Write(b []byte) (int, error) {
	if e := s.n.point("segment-write"); e != nil {
		return 0, e
	}
	return s.w.Write(b)
}
func (n *nativeSession) write(r Record) error {
	if n.broken != nil {
		return n.broken
	}
	if n.intent != nil {
		if e := n.replay(); e != nil {
			return e
		}
	}
	if n.writer != nil && n.now().Sub(n.opened) >= n.cfg.Segment.MaxAge {
		if e := n.roll(); e != nil {
			return e
		}
	}
	if n.writer == nil {
		if e := n.open(); e != nil {
			return e
		}
	}
	rec, e := NativeRecord(r)
	if e != nil {
		return e
	}
	if e = n.point("compression"); e != nil {
		n.broken = e
		return e
	}
	e = n.writer.Append(rec)
	if errors.Is(e, f.RollRequired) {
		if n.accepted == 0 {
			n.broken = fmt.Errorf("capture: first record cannot fit native budget: %w", e)
			return n.broken
		}
		if e = n.roll(); e != nil {
			return e
		}
		if e = n.open(); e != nil {
			return e
		}
		e = n.writer.Append(rec)
	}
	if e != nil {
		n.broken = e
		return e
	}
	n.accepted++
	return nil
}
func (n *nativeSession) stale() error {
	if n.writer != nil && n.now().Sub(n.opened) >= n.cfg.Segment.MaxAge {
		return n.roll()
	}
	return nil
}
func (n *nativeSession) roll() (err error) {
	defer func() {
		if err != nil {
			n.broken = err
		}
	}()
	if n.intent != nil {
		return n.replay()
	}
	if n.writer == nil {
		return nil
	}
	if n.broken != nil {
		return n.broken
	}
	if e := n.point("compression"); e != nil {
		return e
	}
	// Source counters belong to the entire session, not this physical part.
	// Parts deliberately declare unknown loss; the session owns exact counters.
	scope, _ := f.NewFields(map[uint32]any{8: uint64(2), 9: n.id})
	meta := f.Metadata{Machine: f.Value[string]{Present: true, Value: n.machine}, Completeness: 3, Policy: n.policy(), RootExtensions: f.Fields{lossField: mustRaw(scope)}}
	result, e := n.writer.Finalize(meta)
	n.writer = nil
	if e != nil {
		n.broken = e
		return e
	}
	if e = n.point("segment-fsync"); e != nil {
		return e
	}
	if e = n.file.Sync(); e != nil {
		return e
	}
	if e = n.file.Close(); e != nil {
		return e
	}
	n.file = nil
	o := st.Object{Kind: 1, Format: 2, ID: st.Hex(n.tailID), SHA256: st.Hex(result.SHA256), Bytes: result.Bytes, File: fmt.Sprintf("seg-%x.fev", n.tailID)}
	row, e := n.entry(filepath.Join(n.dir, nativeDir, n.tail), o)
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
func mustRaw(v f.Fields) f.Raw { b, _ := f.EncodeFields(v); return b }
func (n *nativeSession) entry(path string, o st.Object) (f.Fields, error) {
	h, e := st.OpenRegular(path)
	if e != nil {
		return nil, e
	}
	defer h.Close()
	m, e := f.OpenMetadata(n.context(), h, int64(o.Bytes), n.limits(), n.scratch())
	if e != nil {
		return nil, e
	}
	sum, _ := f.ParseDigest(o.SHA256)
	id, _ := f.ParseDigest(o.ID)
	row, e := f.NewFields(map[uint32]any{1: n.id, 2: o.File, 3: sum, 4: o.Bytes, 9: uint64(1), 10: uint64(2), 12: id, 13: uint64(2), 14: []uint64{1, 0}, 15: []uint64{1, 0}, 24: id, 253: uint64(0)})
	if e != nil {
		return nil, e
	}
	for to, from := range map[uint32]uint32{5: 3, 6: 10, 7: 6, 8: 7, 17: 8, 18: 9, 22: 11} {
		row[to] = append(f.Raw(nil), m.Root[from]...)
	}
	foot := make([]byte, f.FooterSize)
	if _, e = h.ReadAt(foot, int64(o.Bytes)-f.FooterSize); e != nil {
		return nil, e
	}
	if e = row.Set(16, foot[96:128]); e != nil {
		return nil, e
	}
	return row, nil
}
func (n *nativeSession) replay() error {
	if n.intent == nil {
		return nil
	}
	if n.recovering {
		if e := n.diskGuard(); e != nil {
			return e
		}
	}
	o, e := st.EntryObject(n.intent)
	if e != nil {
		return e
	}
	path := filepath.Join(n.dir, nativeDir, n.tail)
	if _, e = os.Lstat(path); os.IsNotExist(e) {
		path = filepath.Join(n.dir, o.File)
	}
	if e = n.point("object-commit-before"); e != nil {
		return e
	}
	if e = n.store.CommitWorkerNativeObject(n.context(), o, path, n.intent); e != nil {
		return e
	}
	if e = n.point("object-commit-after"); e != nil {
		return e
	}
	sum, _ := f.ParseDigest(o.SHA256)
	found := false
	for _, r := range n.refs {
		v, _ := f.Get[[]byte](r, 3)
		if st.Hex(bytesDigest(v.Value)) == o.ID {
			found = true
			break
		}
	}
	if !found {
		if len(n.refs) >= referenceLimit {
			return st.ErrLimit
		}
		r, e := f.NewFields(map[uint32]any{1: uint64(len(n.refs)), 2: sum, 3: n.tailID})
		if e != nil {
			return e
		}
		n.refs = append(n.refs, r)
		nr, e := f.Get[uint64](n.intent, 5)
		if e != nil {
			return e
		}
		n.committed += nr.Value
	}
	if e = n.save(); e != nil {
		return e
	}
	if e = n.publishSession(); e != nil {
		return e
	}
	n.intent = nil
	n.recoveryTail = ""
	n.recoveryID = f.Digest{}
	n.tail = ""
	n.tailID = f.Digest{}
	n.accepted = 0
	return n.save()
}
func bytesDigest(b []byte) (d f.Digest) { copy(d[:], b); return }
func (n *nativeSession) closeFiles() {
	if n.writer != nil {
		_ = n.writer.Abort()
		n.writer = nil
	}
	if n.file != nil {
		_ = n.file.Close()
		n.file = nil
	}
}
func (n *nativeSession) finish(end time.Time) error {
	defer n.closeFiles()
	if n.broken != nil {
		return n.broken
	}
	if e := n.roll(); e != nil {
		return e
	}
	if !end.IsZero() {
		t, e := f.FromTime(end)
		if e != nil {
			return e
		}
		n.end = &t
	}
	n.final = true
	n.generation++
	if e := n.save(); e != nil {
		return e
	}
	if e := n.publishSession(); e != nil {
		return e
	}
	if e := n.point("journal-remove"); e != nil {
		return e
	}
	if e := os.Remove(n.journal); e != nil {
		return e
	}
	return st.SyncDir(filepath.Dir(n.journal))
}

func (n *nativeSession) context() context.Context {
	if n.ctx != nil {
		return n.ctx
	}
	return context.Background()
}
