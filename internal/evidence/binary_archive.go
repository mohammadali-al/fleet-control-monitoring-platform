package evidence

import (
	"context"
	"io"
	"path/filepath"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/capture"
	f "github.com/mohammadali-al/fleet-control-monitoring-platform/internal/evidenceformat"
	st "github.com/mohammadali-al/fleet-control-monitoring-platform/internal/evidencestore"
)

func (a *Archive) BinaryStore(machine string) (*st.Store, error) {
	dir, e := a.machineDir(machine)
	if e != nil {
		return nil, e
	}
	return st.Open(dir, machine, f.ArchiveManifest)
}
func (a *Archive) binarySegments(machine string) ([]ArchivedSegment, error) {
	store, e := a.BinaryStore(machine)
	if e != nil {
		return nil, e
	}
	objects, e := store.Inventory(context.Background())
	if e != nil {
		return nil, e
	}
	var out []ArchivedSegment
	for _, o := range objects {
		if o.Kind != 1 {
			continue
		}
		p, e := store.ObjectPath(context.Background(), o)
		if e != nil {
			return nil, e
		}
		rel, e := filepath.Rel(store.Root, p)
		if e != nil {
			return nil, e
		}
		seg := ArchivedSegment{SegmentEntry: capture.SegmentEntry{File: o.File, SHA256: o.SHA256, Bytes: int64(o.Bytes)}, Path: filepath.ToSlash(rel), Session: filepath.Base(filepath.Dir(p)), Format: "fev", LogicalID: o.ID}
		if o.Format == 1 {
			seg.Format = "legacy"
			out = append(out, seg)
			continue
		}
		h, e := st.OpenRegular(p)
		if e != nil {
			return nil, e
		}
		m, e := f.OpenMetadata(context.Background(), h, int64(o.Bytes), f.Limits{}, st.Scratch(store.Root))
		if e != nil {
			h.Close()
			return nil, e
		}
		n, e := f.Get[uint64](m.Root, 3)
		if e != nil {
			h.Close()
			return nil, e
		}
		seg.Records = int(n.Value)
		seg.CountsKnown = true
		seg.Compression = "zstd"
		it, e := m.Iterate(context.Background(), 2)
		if e != nil {
			h.Close()
			return nil, e
		}
		seg.MembershipKnown = true
		for {
			r, e := it.Next()
			if e == io.EOF {
				break
			}
			if e != nil {
				h.Close()
				return nil, e
			}
			id, _ := f.Get[string](r, 1)
			state, _ := f.Get[uint64](r, 2)
			if state.Value != 3 || id.Value == "" {
				seg.MembershipKnown = false
			} else {
				seg.Sessions = append(seg.Sessions, id.Value)
			}
		}
		h.Close()
		out = append(out, seg)
	}
	return out, nil
}
