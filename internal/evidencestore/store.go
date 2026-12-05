package evidencestore

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"

	f "github.com/mohammadali-al/fleet-control-monitoring-platform/internal/evidenceformat"
)

// Limits apply to each explicitly bounded inventory/document operation, never
// silently to retained data. Oversize archives remain intact and return ErrLimit.
type Store struct {
	Root, Machine string
	Kind          uint64
	mu            *sync.Mutex
}

var roots sync.Map

func Open(root, machine string, kind uint64) (*Store, error) {
	if !Safe(machine) || (kind != 1 && kind != 2) {
		return nil, f.Corrupt
	}
	if e := os.MkdirAll(root, 0750); e != nil {
		return nil, e
	}
	p, e := filepath.EvalSymlinks(root)
	if e != nil {
		return nil, e
	}
	p, e = filepath.Abs(p)
	if e != nil {
		return nil, e
	}
	m, _ := roots.LoadOrStore(p, &sync.Mutex{})
	return &Store{p, machine, kind, m.(*sync.Mutex)}, nil
}
func (s *Store) Path(rel string) (string, error) { return Confined(s.Root, rel) }
func (s *Store) manifest(ctx context.Context) (*Document, error) {
	p, e := s.Path(ManifestName)
	if e != nil {
		return nil, e
	}
	d, e := ReadFile(ctx, p, false)
	if e == nil {
		e = d.Bind(s.Machine)
	}
	if os.IsNotExist(e) {
		id, _ := f.NewFields(map[uint32]any{1: []uint64{1, 0}, 2: uint64(1), 3: s.Machine, 4: uint64(0), 5: f.MachineID(s.Machine), 6: s.Kind, 7: uint64(3), 8: map[uint32]any{1: uint64(0), 2: nil}, 9: map[uint32]any{1: uint64(0), 2: nil}})
		p, _ := page(1, 0, []f.Fields{id})
		return &Document{Kind: s.Kind, Identity: id, Pages: []f.Fields{p}}, nil
	}
	return d, e
}
func (s *Store) Inventory(ctx context.Context) ([]Object, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.inventory(ctx)
}
func (s *Store) inventory(ctx context.Context) ([]Object, error) {
	d, e := s.manifest(ctx)
	if e != nil {
		return nil, e
	}
	var out []Object
	if e = d.Rows(2, func(r f.Fields) error {
		typ, e := field[uint64](r, 253)
		if e != nil {
			return e
		}
		if typ == 1 {
			return nil
		}
		o, e := EntryObject(r)
		if e != nil {
			return e
		}
		out = append(out, o)
		return nil
	}); e != nil {
		return nil, e
	}
	// Finalized session files are discoverable independently, even without segments
	// or a manifest reference (e.g. finalization following the last segment ack).
	entries, e := os.ReadDir(s.Root)
	if e != nil {
		return nil, e
	}
	for _, ent := range entries {
		if ent.IsDir() || len(ent.Name()) < 13 || ent.Name()[:8] != "session-" || filepath.Ext(ent.Name()) != ".cbor" {
			continue
		}
		p, e := s.Path(ent.Name())
		if e != nil {
			return nil, e
		}
		doc, e := ReadFile(ctx, p, true)
		if e != nil {
			return nil, e
		}
		if e = doc.Bind(s.Machine); e != nil {
			return nil, e
		}
		o, e := SessionObject(doc)
		if e != nil {
			return nil, e
		}
		if o.File != ent.Name() {
			return nil, f.Corrupt
		}
		out = append(out, o)
		if len(out) > MaxDocument/64 {
			return nil, ErrLimit
		}
	}
	p, e := s.Path(ManifestName)
	if e != nil {
		return nil, e
	}
	if st, e := os.Stat(p); e == nil {
		out = append(out, Object{Kind: 3, ID: Hex(f.MachineID(s.Machine)), SHA256: Hex(d.Digest), Bytes: uint64(st.Size()), File: ManifestName})
	} else if !os.IsNotExist(e) {
		return nil, e
	}
	if len(out) > MaxDocument/64 {
		return nil, ErrLimit
	}
	return out, nil
}
func (s *Store) objectPath(ctx context.Context, o Object) (string, error) {
	if e := o.Validate(); e != nil {
		return "", e
	}
	if o.Kind != 1 {
		if o.Kind == 3 && s.Kind == f.ArchiveManifest {
			return s.Path(".sources/manifest-" + o.SHA256 + ".cbor")
		}
		return s.Path(o.File)
	}
	d, e := s.manifest(ctx)
	if e != nil {
		return "", e
	}
	var rel string
	e = d.Rows(2, func(r f.Fields) error {
		typ, _ := field[uint64](r, 253)
		if typ != 0 {
			return nil
		}
		got, e := EntryObject(r)
		if e != nil {
			return e
		}
		if got.Key() == o.Key() {
			if s.Kind == 1 {
				rel = got.File
			} else {
				rel, e = field[string](r, 21)
				if e != nil {
					return e
				}
			}
		}
		return nil
	})
	if e != nil {
		return "", e
	}
	if rel == "" {
		return "", os.ErrNotExist
	}
	return s.Path(rel)
}
func (s *Store) ObjectPath(ctx context.Context, o Object) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.objectPath(ctx, o)
}
func (s *Store) Need(ctx context.Context, o Object) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, e := s.objectPath(ctx, o)
	if os.IsNotExist(e) {
		return true, nil
	}
	if e != nil {
		return false, e
	}
	if e = Verify(ctx, p, o, s.Machine); e != nil {
		return true, nil
	}
	if o.Kind == 2 {
		index, e := s.manifest(ctx)
		if e != nil {
			return false, e
		}
		matched := false
		_ = index.Rows(5, func(r f.Fields) error {
			id, _ := field[string](r, 1)
			sum, _ := digest(r, 3)
			gen, _ := field[uint64](r, 5)
			if id == o.Session && sum == o.SHA256 && gen == o.Generation {
				matched = true
			}
			return nil
		})
		if !matched {
			return true, nil
		}
	}
	return false, nil
}
func (s *Store) Partial(o Object) (string, error) {
	if e := o.Validate(); e != nil {
		return "", e
	}
	sum := sha256.Sum256([]byte(s.Machine + ":" + o.Key()))
	p, e := s.Path(fmt.Sprintf(".partial/%x.part", sum))
	if e != nil {
		return "", e
	}
	if e = os.MkdirAll(filepath.Dir(p), 0750); e != nil {
		return "", e
	}
	return p, nil
}
func (s *Store) publish(ctx context.Context, part, rel string, o Object) error {
	p, e := s.Path(rel)
	if e != nil {
		return e
	}
	if e = os.MkdirAll(filepath.Dir(p), 0750); e != nil {
		return e
	}
	if h, e := OpenRegular(p); e == nil {
		h.Close()
		if e = Verify(ctx, p, o, s.Machine); e == nil {
			return nil
		}
		return ErrConflict
	} else if !os.IsNotExist(e) {
		return e
	}
	h, e := OpenRegular(part)
	if e != nil {
		return e
	}
	if e = h.Sync(); e != nil {
		h.Close()
		return e
	}
	h.Close()
	if e = os.Rename(part, p); e != nil {
		return e
	}
	return SyncDir(filepath.Dir(p))
}

// CommitObject preserves the offered entry's raw optional fields and checks its
// physical binding. src may be the source manifest entry (including provenance).
func (s *Store) CommitObject(ctx context.Context, o Object, part string, src f.Fields) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if o.Kind != 1 {
		return f.Corrupt
	}
	if e := Verify(ctx, part, o, s.Machine); e != nil {
		return e
	}
	if o.Format != 1 {
		h, e := OpenRegular(part)
		if e != nil {
			return e
		}
		m, e := InspectSegment(ctx, h, o, s.Machine, s.Root)
		if e == nil {
			e = bindEntry(h, o, src, m)
		}
		h.Close()
		if e != nil {
			return e
		}
	}
	d, e := s.manifest(ctx)
	if e != nil {
		return e
	}
	var existing f.Fields
	_ = d.Rows(2, func(r f.Fields) error {
		got, e := EntryObject(r)
		if e == nil && got.ID == o.ID {
			existing = r
		}
		return nil
	})
	if existing != nil {
		got, e := EntryObject(existing)
		if e != nil {
			return e
		}
		if got.SHA256 != o.SHA256 {
			return ErrConflict
		}
		p, e := s.objectPath(ctx, got)
		if e != nil {
			return e
		}
		if Verify(ctx, p, got, s.Machine) == nil {
			return nil
		}
	}
	session := "_unattributed"
	if o.Format != 1 {
		h, e := OpenRegular(part)
		if e != nil {
			return e
		}
		m, e := InspectSegment(ctx, h, o, s.Machine, s.Root)
		defer h.Close()
		if e != nil {
			return e
		}
		it, e := m.Iterate(ctx, 2)
		if e != nil {
			return e
		}
		var members []string
		for {
			r, e := it.Next()
			if e == io.EOF {
				break
			}
			if e != nil {
				return e
			}
			state, e := field[uint64](r, 2)
			if e != nil {
				return e
			}
			id, _ := field[string](r, 1)
			if state == 3 && id != "" {
				members = append(members, id)
			} else {
				members = append(members, "")
			}
			if len(members) > MaxObjects {
				return ErrLimit
			}
		}
		if len(members) == 1 && members[0] != "" {
			session = Hex(f.SessionID(f.MachineID(s.Machine), members[0]))
		} else if len(members) > 1 {
			session = "_mixed-" + o.SHA256
		}
	}
	rel := o.File
	if s.Kind == 2 {
		rel = session + "/" + o.File
	}
	if e = s.publish(ctx, part, rel, o); e != nil {
		return e
	}
	r := src.Clone()
	if r == nil {
		r = f.Fields{}
		_ = r.Set(253, uint64(0))
		_ = r.Set(2, o.File)
		sum, _ := f.ParseDigest(o.SHA256)
		_ = r.Set(3, sum)
		_ = r.Set(4, o.Bytes)
		id, _ := f.ParseDigest(o.ID)
		_ = r.Set(12, id)
		_ = r.Set(13, uint64(o.Format))
	}
	got, e := EntryObject(r)
	if e != nil || got != o {
		return f.Corrupt
	}
	if s.Kind == 2 {
		_ = r.Set(19, session)
		_ = r.Set(21, rel)
	}
	if existing != nil {
		for _, p := range d.Pages {
			rows, _ := field[[]f.Fields](p, 3)
			for i, x := range rows {
				id, _ := digest(x, 12)
				if id == o.ID {
					rows[i] = r
				}
			}
			_ = p.Set(3, rows)
		}
	} else {
		if len(d.Pages) >= MaxPages {
			return ErrLimit
		}
		if e = appendRow(d, 2, r); e != nil {
			return e
		}
	}
	return s.writeManifest(ctx, d)
}
func (s *Store) writeManifest(ctx context.Context, d *Document) error {
	var n, refs uint64
	var first, firstRef any
	for i, p := range d.Pages {
		_ = p.Set(2, uint64(i))
		k, _ := field[uint64](p, 1)
		rows, _ := field[[]f.Fields](p, 3)
		if k == 2 {
			for _, r := range rows {
				typ, _ := field[uint64](r, 253)
				if typ == 0 {
					if first == nil {
						first = uint64(i)
					}
					n++
				}
			}
		}
		if k == 5 {
			if firstRef == nil {
				firstRef = uint64(i)
			}
			refs += uint64(len(rows))
		}
	}
	_ = d.Identity.Set(8, map[uint32]any{1: n, 2: first})
	_ = d.Identity.Set(9, map[uint32]any{1: refs, 2: firstRef})
	_ = d.Identity.Set(6, s.Kind)
	_ = d.Pages[0].Set(3, []f.Fields{d.Identity})
	gen, _ := field[uint64](d.Identity, 4)
	if gen == ^uint64(0) {
		return ErrLimit
	}
	_ = d.Identity.Set(4, gen+1)
	_ = d.Pages[0].Set(3, []f.Fields{d.Identity})
	p, e := s.Path(ManifestName)
	if e != nil {
		return e
	}
	return Atomic(ctx, p, func(w io.Writer) error { _, e := d.Write(ctx, w); return e })
}

// SessionReferences preserves source order AND repeated occurrences. Object byte
// deduplication must never deduplicate these capture references (including future
// one-to-many conversion receipts expanded by the converter in source order).
func SessionReferences(d *Document) ([]string, error) {
	var refs []string
	e := d.Rows(3, func(r f.Fields) error {
		sum, e := digest(r, 2)
		if e != nil {
			return e
		}
		refs = append(refs, sum)
		if len(refs) > MaxDocument/64 {
			return ErrLimit
		}
		return nil
	})
	return refs, e
}
func (s *Store) sessionDependencies(ctx context.Context, d *Document, selected ...*Document) error {
	list, _ := f.Get[f.Fields](d.Identity, 17)
	if !list.Present || list.Null {
		if _, native := d.Identity[NativeSessionState]; native {
			return f.Corrupt
		}
		return nil
	}
	refs, e := SessionReferences(d)
	if e != nil {
		return e
	}
	if _, ok := d.Identity[18]; ok {
		want, e := digest(d.Identity, 18)
		if e == nil {
			got, e := rootHash(refs)
			if e != nil || got != want {
				return f.Corrupt
			}
		}
	}
	var index *Document
	if len(selected) > 0 {
		index = selected[0]
	} else {
		index, e = s.manifest(ctx)
		if e != nil {
			return e
		}
	}
	byHash := map[string]f.Fields{}
	if e = index.Rows(2, func(r f.Fields) error {
		typ, _ := field[uint64](r, 253)
		if typ != 0 {
			return nil
		}
		o, e := EntryObject(r)
		if e != nil {
			return e
		}
		byHash[o.SHA256] = r
		return nil
	}); e != nil {
		return e
	}
	session, e := field[string](d.Identity, 2)
	if e != nil {
		return e
	}
	counts := map[string]uint64{}
	known := map[string]bool{}
	var records uint64
	allCounts := true
	for _, sum := range refs {
		n, verified := counts[sum]
		if !verified {
			r, ok := byHash[sum]
			if !ok {
				return ErrDependencies
			}
			o, e := EntryObject(r)
			if e != nil {
				return e
			}
			var p string
			path, _ := f.Get[string](r, 21)
			if path.Present && !path.Null && path.Value != "" {
				p, e = s.Path(path.Value)
			} else {
				if index.Kind == f.WorkerManifest {
					p, e = s.Path(o.File)
				} else {
					p, e = s.objectPath(ctx, o)
				}
			}
			if e != nil {
				return e
			}
			if e = Verify(ctx, p, o, s.Machine); e != nil {
				return e
			}
			if o.Format == 1 {
				declared, _ := f.Get[string](r, 1)
				nr, _ := f.Get[uint64](r, 5)
				if declared.Present && declared.Value != "" && declared.Value != session {
					return ErrConflict
				}
				known[sum] = declared.Present && declared.Value == session && nr.Present && !nr.Null
				n = nr.Value
			} else {
				h, e := OpenRegular(p)
				if e != nil {
					return e
				}
				m, e := f.OpenMetadata(ctx, h, int64(o.Bytes), f.Limits{}, Scratch(s.Root))
				if e != nil {
					h.Close()
					return e
				}
				it, e := m.Iterate(ctx, 2)
				if e != nil {
					h.Close()
					return e
				}
				matched := false
				for {
					r, e := it.Next()
					if e == io.EOF {
						break
					}
					if e != nil {
						h.Close()
						return e
					}
					id, _ := field[string](r, 1)
					state, _ := field[uint64](r, 2)
					if state == 3 && id == session {
						n, e = field[uint64](r, 3)
						if e != nil {
							h.Close()
							return e
						}
						matched = true
					}
				}
				h.Close()
				if !matched {
					return ErrConflict
				}
				known[sum] = true
			}
			counts[sum] = n
		}
		if !known[sum] {
			allCounts = false
		}
		if n > ^uint64(0)-records {
			return f.Corrupt
		}
		records += n
	}
	if n, e := field[uint64](d.Identity, 15); e == nil && allCounts && n != records {
		return f.Corrupt
	}
	return nil
}
func (s *Store) CommitSession(ctx context.Context, o Object, part string) error {
	return s.commitSession(ctx, o, part, func(ctx context.Context, d *Document) error { return s.sessionDependencies(ctx, d) })
}

// commitSession is the shared conflict/version/atomic publication transaction.
// Network/archive callers keep full dependencies; local capture uses its bounded
// durable verification cache through a separate explicit worker-only API.
func (s *Store) commitSession(ctx context.Context, o Object, part string, dependencies func(context.Context, *Document) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if o.Kind != 2 {
		return f.Corrupt
	}
	if e := Verify(ctx, part, o, s.Machine); e != nil {
		return e
	}
	d, e := ReadFile(ctx, part, true)
	if e != nil {
		return e
	}
	p, e := s.Path(o.File)
	if e != nil {
		return e
	}
	if old, e := ReadFile(ctx, p, true); e == nil {
		prior, e := SessionObject(old)
		if e != nil {
			return e
		}
		if prior.SHA256 != o.SHA256 && (!prior.Versioned || !o.Versioned || prior.Final || o.Generation <= prior.Generation) {
			return ErrConflict
		}
	} else if !os.IsNotExist(e) {
		return e
	}
	if e = dependencies(ctx, d); e != nil {
		return e
	}
	if old, e := ReadFile(ctx, p, true); e == nil {
		prior, _ := SessionObject(old)
		version, e := s.Path(".versions/" + prior.File + "-" + prior.SHA256 + ".cbor")
		if e != nil {
			return e
		}
		if e = Atomic(ctx, version, func(w io.Writer) error {
			h, e := OpenRegular(p)
			if e != nil {
				return e
			}
			defer h.Close()
			_, e = io.Copy(w, h)
			return e
		}); e != nil {
			return e
		}
	}
	version, e := s.Path(".versions/" + o.File + "-" + o.SHA256 + ".cbor")
	if e != nil {
		return e
	}
	if e = Atomic(ctx, version, func(w io.Writer) error {
		h, e := OpenRegular(part)
		if e != nil {
			return e
		}
		defer h.Close()
		_, e = io.Copy(w, h)
		return e
	}); e != nil {
		return e
	}
	if e = Atomic(ctx, p, func(w io.Writer) error {
		h, e := OpenRegular(part)
		if e != nil {
			return e
		}
		defer h.Close()
		_, e = io.Copy(w, h)
		return e
	}); e != nil {
		return e
	}
	index, e := s.manifest(ctx)
	if e != nil {
		return e
	}
	id, _ := f.ParseDigest(o.ID)
	sum, _ := f.ParseDigest(o.SHA256)
	row, _ := f.NewFields(map[uint32]any{1: o.Session, 2: o.File, 3: sum, 4: o.Bytes, 5: o.Generation, 6: id})
	found := false
	for _, p := range index.Pages {
		k, _ := field[uint64](p, 1)
		if k != 5 {
			continue
		}
		rows, _ := field[[]f.Fields](p, 3)
		for i, r := range rows {
			v, _ := field[string](r, 1)
			if v == o.Session {
				rows[i] = row
				found = true
			}
		}
		_ = p.Set(3, rows)
	}
	if !found {
		if e = appendRow(index, 5, row); e != nil {
			return e
		}
	}
	return s.writeManifest(ctx, index)
}

// ImportManifest retains an exact source copy after all referenced bytes exist.
// The active archive index keeps its union and source page extensions/provenance.
func (s *Store) ImportManifest(ctx context.Context, o Object, part string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if o.Kind != 3 {
		return f.Corrupt
	}
	if e := Verify(ctx, part, o, s.Machine); e != nil {
		return e
	}
	src, e := ReadFile(ctx, part, false)
	if e != nil {
		return e
	}
	if e = src.Rows(2, func(r f.Fields) error {
		typ, _ := field[uint64](r, 253)
		if typ != 0 {
			return nil
		}
		o, e := EntryObject(r)
		if e != nil {
			return e
		}
		p, e := s.objectPath(ctx, o)
		if e != nil {
			return ErrDependencies
		}
		if e = Verify(ctx, p, o, s.Machine); e != nil {
			return e
		}
		return s.validateEntry(ctx, o, r)
	}); e != nil {
		return e
	}
	if e = src.Rows(5, func(r f.Fields) error {
		name, e := field[string](r, 2)
		if e != nil {
			return e
		}
		sum, e := digest(r, 3)
		if e != nil {
			return e
		}
		p, e := s.Path(name)
		if e != nil {
			return e
		}
		d, e := ReadFile(ctx, p, true)
		if e != nil || Hex(d.Digest) != sum {
			p, e = s.Path(".versions/" + name + "-" + sum + ".cbor")
			if e != nil {
				return e
			}
			d, e = ReadFile(ctx, p, true)
			if e != nil || Hex(d.Digest) != sum {
				return ErrDependencies
			}
		}
		if e = d.Bind(s.Machine); e != nil {
			return e
		}
		got, e := SessionObject(d)
		if e != nil || got.File != name {
			return f.Corrupt
		}
		id, _ := field[string](r, 1)
		if id != got.Session {
			return f.Corrupt
		}
		size, e := field[uint64](r, 4)
		if e != nil || size != got.Bytes {
			return f.Corrupt
		}
		logical, e := digest(r, 6)
		if e != nil || logical != got.ID {
			return f.Corrupt
		}
		gen, e := field[uint64](r, 5)
		if e != nil || gen != got.Generation {
			return f.Corrupt
		}
		return nil
	}); e != nil {
		return e
	}
	rel := ".sources/manifest-" + o.SHA256 + ".cbor"
	return s.publish(ctx, part, rel, o)
}
func (s *Store) Entry(ctx context.Context, o Object) (f.Fields, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, e := s.manifest(ctx)
	if e != nil {
		return nil, e
	}
	var out f.Fields
	e = d.Rows(2, func(r f.Fields) error {
		got, e := EntryObject(r)
		if e == nil && got.Key() == o.Key() {
			out = r.Clone()
		}
		return nil
	})
	if e != nil {
		return nil, e
	}
	if out == nil {
		return nil, os.ErrNotExist
	}
	return out, nil
}

// StableSource is one bounded active open transfer. The whole digest is checked
// once; subsequent ranges verify filesystem identity/size/mtime without rescans.
type StableSource struct {
	File   *os.File
	info   os.FileInfo
	Path   string
	Object Object
}

func (s *Store) OpenSource(ctx context.Context, o Object) (*StableSource, error) {
	p, e := s.ObjectPath(ctx, o)
	if e != nil {
		return nil, e
	}
	h, e := OpenRegular(p)
	if e != nil {
		return nil, e
	}
	st, e := h.Stat()
	if e != nil {
		h.Close()
		return nil, e
	}
	sum, e := Hash(ctx, h, o.Bytes)
	if e != nil || sum != o.SHA256 {
		h.Close()
		return nil, f.Corrupt
	}
	v := &StableSource{h, st, p, o}
	if e = v.Unchanged(); e != nil {
		h.Close()
		return nil, e
	}
	return v, nil
}
func (s *StableSource) Unchanged() error {
	a, e := s.File.Stat()
	if e != nil {
		return e
	}
	b, e := os.Stat(s.Path)
	if e != nil {
		return e
	}
	if !os.SameFile(s.info, a) || !os.SameFile(a, b) || a.Size() != s.info.Size() || !a.ModTime().Equal(s.info.ModTime()) || !b.ModTime().Equal(a.ModTime()) {
		return errors.New("evidence store: source changed")
	}
	return nil
}
func SortObjects(v []Object) {
	sort.SliceStable(v, func(i, j int) bool { return v[i].Kind < v[j].Kind })
}

// InventoryPage is a bounded network offer. Cursor is a byte-identity snapshot
// plus ordinal; any mutation requires a fresh offer, never a skipped object.
func (s *Store) InventoryPage(ctx context.Context, cursor string, limit int) ([]Object, string, error) {
	if limit < 1 || limit > MaxObjects {
		return nil, "", ErrLimit
	}
	all, e := s.Inventory(ctx)
	if e != nil {
		return nil, "", e
	}
	SortObjects(all)
	sum := sha256.New()
	var manifest *Object
	var objects []Object
	for _, o := range all {
		fmt.Fprint(sum, o.Key(), o.Bytes, o.Generation)
		if o.Kind == 3 {
			v := o
			manifest = &v
		} else {
			objects = append(objects, o)
		}
	}
	snapshot := fmt.Sprintf("%x", sum.Sum(nil))
	start := 0
	if cursor != "" {
		parts := strings.Split(cursor, ":")
		if len(parts) != 2 {
			return nil, "", f.Corrupt
		}
		key := parts[0]
		n, e := strconv.Atoi(parts[1])
		if e != nil {
			return nil, "", e
		}
		if key != snapshot || n < 0 || n > len(objects) {
			return nil, "", ErrConflict
		}
		start = n
	}
	take := limit
	if manifest != nil {
		take--
	}
	if take < 1 {
		return nil, "", ErrLimit
	}
	end := min(len(objects), start+take)
	out := append([]Object(nil), objects[start:end]...)
	if manifest != nil {
		out = append(out, *manifest)
	}
	next := ""
	if end < len(objects) {
		next = fmt.Sprintf("%s:%d", snapshot, end)
	}
	return out, next, nil
}

// ValidateSession verifies ordered roots and physical dependency multiplicity
// without publishing; shared by backup/restore and future metadata consumers.
func (s *Store) ValidateSession(ctx context.Context, d *Document) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := d.Bind(s.Machine); e != nil {
		return e
	}
	return s.sessionDependencies(ctx, d)
}

func appendRow(d *Document, kind uint64, row f.Fields) error {
	for _, p := range d.Pages {
		k, _ := field[uint64](p, 1)
		if k != kind {
			continue
		}
		rows, _ := field[[]f.Fields](p, 3)
		if len(rows) >= 128 {
			continue
		}
		candidate := p.Clone()
		if e := candidate.Set(3, append(rows, row)); e != nil {
			return e
		}
		raw, e := f.EncodeFields(candidate)
		if e != nil || len(raw) > f.MaxPage {
			continue
		}
		for k, v := range candidate {
			p[k] = v
		}
		return nil
	}
	if len(d.Pages) >= MaxPages {
		return ErrLimit
	}
	p, e := page(kind, uint64(len(d.Pages)), []f.Fields{row})
	if e != nil {
		return e
	}
	d.Pages = append(d.Pages, p)
	return nil
}
func (s *Store) ValidateSessionAgainst(ctx context.Context, d, index *Document) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := d.Bind(s.Machine); e != nil {
		return e
	}
	return s.sessionDependencies(ctx, d, index)
}

// ValidateEntry also runs for already-present objects: a new source manifest
// cannot silently introduce contradictory known facts for unchanged bytes.
func (s *Store) ValidateEntry(ctx context.Context, o Object, row f.Fields) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.validateEntry(ctx, o, row)
}
func (s *Store) validateEntry(ctx context.Context, o Object, row f.Fields) error {
	got, e := EntryObject(row)
	if e != nil || got != o {
		return f.Corrupt
	}
	p, e := s.objectPath(ctx, o)
	if e != nil {
		return e
	}
	if e = Verify(ctx, p, o, s.Machine); e != nil {
		return e
	}
	if o.Format == 1 {
		return nil
	}
	h, e := OpenRegular(p)
	if e != nil {
		return e
	}
	defer h.Close()
	m, e := InspectSegment(ctx, h, o, s.Machine, s.Root)
	if e != nil {
		return e
	}
	return bindEntry(h, o, row, m)
}

// Needs validates a bounded offer page against one consistent manifest snapshot.
// This avoids rereading/parsing the complete archive index once per metadata-only
// session during replay. Physical object verification remains linear opaque I/O.
func (s *Store) Needs(ctx context.Context, objects []Object) (map[string]bool, error) {
	if len(objects) > MaxObjects {
		return nil, ErrLimit
	}
	s.mu.Lock()
	locked := true
	defer func() {
		if locked {
			s.mu.Unlock()
		}
	}()
	index, e := s.manifest(ctx)
	if e != nil {
		return nil, e
	}
	paths := map[string]string{}
	if e = index.Rows(2, func(row f.Fields) error {
		typ, _ := field[uint64](row, 253)
		if typ != 0 {
			return nil
		}
		o, e := EntryObject(row)
		if e != nil {
			return e
		}
		rel := o.File
		if s.Kind == f.ArchiveManifest {
			rel, e = field[string](row, 21)
			if e != nil {
				return e
			}
		}
		paths[o.Key()] = rel
		return nil
	}); e != nil {
		return nil, e
	}
	refs := map[string]f.Fields{}
	if e = index.Rows(5, func(row f.Fields) error {
		id, e := field[string](row, 1)
		if e != nil {
			return e
		}
		refs[id] = row
		return nil
	}); e != nil {
		return nil, e
	}
	s.mu.Unlock()
	locked = false
	out := make(map[string]bool, len(objects))
	for _, o := range objects {
		if e = o.Validate(); e != nil {
			return nil, e
		}
		need := true
		var rel string
		switch o.Kind {
		case 1:
			rel = paths[o.Key()]
		case 2:
			row := refs[o.Session]
			sum, _ := digest(row, 3)
			id, _ := digest(row, 6)
			gen, _ := field[uint64](row, 5)
			size, _ := field[uint64](row, 4)
			if sum == o.SHA256 && id == o.ID && gen == o.Generation && size == o.Bytes {
				rel = o.File
			}
		}
		if rel != "" {
			p, e := s.Path(rel)
			if e != nil {
				return nil, e
			}
			need = Verify(ctx, p, o, s.Machine) != nil
		}
		out[o.Key()] = need
	}
	return out, nil
}
