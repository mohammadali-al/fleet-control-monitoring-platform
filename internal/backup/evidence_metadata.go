package backup

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	f "github.com/mohammadali-al/fleet-control-monitoring-platform/internal/evidenceformat"
	st "github.com/mohammadali-al/fleet-control-monitoring-platform/internal/evidencestore"
)

// Metadata depends on physical objects; lexical ordering is insufficient.
func dependencyRank(p string) int {
	n := filepath.Base(p)
	if n == "manifest.cbor" || strings.HasPrefix(n, "manifest-") && strings.HasSuffix(n, ".cbor") {
		return 3
	}
	if n == "manifest.json" {
		return 3
	}
	if strings.HasPrefix(n, "session-") && (strings.HasSuffix(n, ".cbor") || strings.HasSuffix(n, ".json")) {
		return 2
	}
	return 0
}
func dependencySort(v []FileEntry) {
	sort.SliceStable(v, func(i, j int) bool {
		a, b := dependencyRank(v[i].Path), dependencyRank(v[j].Path)
		if a != b {
			return a < b
		}
		return v[i].Path < v[j].Path
	})
}

// validateBinaryMetadata opens bounded index/documents only. Opaque hashes bind
// dependencies; packet blocks are never decoded. Restore invokes it on staged
// metadata before replacing the prior visible document.
func validateBinaryMetadata(ctx context.Context, base, rel, file string, selected ...string) error {
	if !strings.HasSuffix(rel, ".cbor") || !strings.HasPrefix(rel, "archive/") {
		return nil
	}
	parts := strings.Split(rel, "/")
	if len(parts) < 3 || !st.Safe(parts[1]) {
		return f.Corrupt
	}
	root, e := filepath.EvalSymlinks(filepath.Join(base, "archive", parts[1]))
	if e != nil {
		return e
	}
	layout := f.ArchiveManifest
	indexPath := filepath.Join(root, st.ManifestName)
	if len(selected) > 0 {
		indexPath = filepath.Join(selected[0], "archive", parts[1], st.ManifestName)
	}
	if index, err := st.ReadFile(ctx, indexPath, false); err == nil {
		layout = index.Kind
	} else if !os.IsNotExist(err) {
		return err
	}
	store, e := st.Open(root, parts[1], layout)
	if e != nil {
		return e
	}
	session := strings.HasPrefix(filepath.Base(rel), "session-")
	doc, e := st.ReadFile(ctx, file, session)
	if e != nil {
		return e
	}
	if e = doc.Bind(parts[1]); e != nil {
		return e
	}
	var selectedIndex *st.Document
	if len(selected) > 0 {
		p := filepath.Join(selected[0], "archive", parts[1], st.ManifestName)
		selectedIndex, e = st.ReadFile(ctx, p, false)
		if e != nil && !os.IsNotExist(e) {
			return e
		}
	}
	if session {
		o, e := st.SessionObject(doc)
		if e != nil {
			return e
		}
		name := filepath.Base(rel)
		if strings.Contains(rel, "/.versions/") {
			if name != o.File+"-"+o.SHA256+".cbor" {
				return f.Corrupt
			}
		} else if name != o.File {
			return f.Corrupt
		}
		if selectedIndex != nil {
			return store.ValidateSessionAgainst(ctx, doc, selectedIndex)
		}
		return store.ValidateSession(ctx, doc)
	}
	if e = doc.Rows(2, func(row f.Fields) error {
		typ, _ := f.Get[uint64](row, 253)
		if typ.Value != 0 {
			return nil
		}
		o, e := st.EntryObject(row)
		if e != nil {
			return e
		}
		var p string
		path, _ := f.Get[string](row, 21)
		if path.Present && !path.Null && path.Value != "" {
			p, e = store.Path(path.Value)
		} else {
			if selectedIndex != nil {
				_ = selectedIndex.Rows(2, func(r f.Fields) error {
					v, e := st.EntryObject(r)
					if e == nil && v.Key() == o.Key() {
						path, _ := f.Get[string](r, 21)
						if path.Present {
							p, e = store.Path(path.Value)
						} else if selectedIndex.Kind == f.WorkerManifest {
							p, e = store.Path(v.File)
						}
					}
					return nil
				})
				if p == "" {
					e = st.ErrDependencies
				}
			} else {
				p, e = store.ObjectPath(ctx, o)
			}
		}
		if e != nil {
			return fmt.Errorf("%w: %s", st.ErrDependencies, o.File)
		}
		return st.Verify(ctx, p, o, parts[1])
	}); e != nil {
		return e
	}
	return doc.Rows(5, func(row f.Fields) error {
		name, _ := f.Get[string](row, 2)
		sum, _ := f.Get[[]byte](row, 3)
		if !name.Present || len(sum.Value) != 32 {
			return f.Corrupt
		}
		var d f.Digest
		copy(d[:], sum.Value)
		p, e := store.Path(name.Value)
		if len(selected) > 0 {
			candidate := filepath.Join(selected[0], "archive", parts[1], name.Value)
			if _, err := os.Stat(candidate); err == nil {
				p = candidate
			}
		}
		if e != nil {
			return e
		}
		got, e := st.ReadFile(ctx, p, true)
		if e == nil && got.Digest == d {
			return nil
		}
		p, e = store.Path(".versions/" + name.Value + "-" + st.Hex(d) + ".cbor")
		if e != nil {
			return e
		}
		got, e = st.ReadFile(ctx, p, true)
		if e != nil || got.Digest != d {
			return st.ErrDependencies
		}
		return nil
	})
}

var _ io.Reader
var _ = os.ErrNotExist

func sortRestoreFiles(v []string) {
	sort.SliceStable(v, func(i, j int) bool {
		a, b := dependencyRank(v[i]), dependencyRank(v[j])
		if a != b {
			return a < b
		}
		return v[i] < v[j]
	})
}

func restoreLocal(ctx context.Context, stage, dest, rel string, overwrite bool) (FileEntry, restoreStatus, error) {
	src, e := st.Confined(stage, rel)
	if e != nil {
		return FileEntry{}, 0, e
	}
	sum, e := hashFile(src)
	if e != nil {
		return FileEntry{}, 0, e
	}
	if e = os.MkdirAll(dest, 0750); e != nil {
		return FileEntry{}, 0, e
	}
	root, e := filepath.EvalSymlinks(dest)
	if e != nil {
		return FileEntry{}, 0, e
	}
	target, e := st.Confined(root, rel)
	if e != nil {
		return FileEntry{}, 0, e
	}
	if old, e := hashFile(target); e == nil {
		if old == sum {
			return FileEntry{}, restoreSame, nil
		}
		if !overwrite {
			return FileEntry{}, restoreConflict, nil
		}
	} else if !os.IsNotExist(e) {
		return FileEntry{}, 0, e
	}
	h, e := st.OpenRegular(src)
	if e != nil {
		return FileEntry{}, 0, e
	}
	defer h.Close()
	info, e := h.Stat()
	if e != nil {
		return FileEntry{}, 0, e
	}
	e = st.Atomic(ctx, target, func(w io.Writer) error { _, e := io.Copy(w, h); return e })
	if e != nil {
		return FileEntry{}, 0, e
	}
	if strings.HasPrefix(rel, "ca/") {
		if e = os.Chmod(target, 0600); e != nil {
			return FileEntry{}, 0, e
		}
		if e = os.Chmod(filepath.Dir(target), 0700); e != nil {
			return FileEntry{}, 0, e
		}
	}
	return FileEntry{Path: rel, Size: info.Size(), SHA256: sum}, restoreWritten, nil
}

type budgetWriter struct {
	w    io.Writer
	left int64
}

func (w *budgetWriter) Write(p []byte) (int, error) {
	if int64(len(p)) > w.left {
		return 0, fmt.Errorf("backup: metadata scratch budget exceeded")
	}
	n, e := w.w.Write(p)
	w.left -= int64(n)
	return n, e
}
func hasArchiveConflict(v []string) bool {
	for _, p := range v {
		if strings.HasPrefix(p, "archive/") {
			return true
		}
	}
	return false
}

// validateCapturedSet binds references to the exact scan/upload set, rather than
// to objects that merely happen to exist locally after a concurrent ingest.
// Upload verifies the same captured hashes remotely before metadata can follow.
func validateCapturedSet(ctx context.Context, base string, files []FileEntry) error {
	byPath := map[string]FileEntry{}
	byMachineHash := map[string]bool{}
	for _, e := range files {
		byPath[e.Path] = e
		parts := strings.Split(e.Path, "/")
		if len(parts) >= 3 && parts[0] == "archive" {
			byMachineHash[parts[1]+":"+e.SHA256] = true
		}
	}
	for _, entry := range files {
		if !strings.HasPrefix(entry.Path, "archive/") || !strings.HasSuffix(entry.Path, ".cbor") {
			continue
		}
		parts := strings.Split(entry.Path, "/")
		if len(parts) < 3 {
			return f.Corrupt
		}
		p, e := st.Confined(base, entry.Path)
		if e != nil {
			return e
		}
		h, e := st.OpenRegular(p)
		if e != nil {
			return e
		}
		session := strings.HasPrefix(filepath.Base(entry.Path), "session-")
		doc, e := st.ReadDocument(ctx, io.NewSectionReader(h, 0, entry.Size), session)
		h.Close()
		if e != nil {
			return e
		}
		if st.Hex(doc.Digest) != entry.SHA256 {
			return fmt.Errorf("backup: metadata changed after snapshot")
		}
		if e = doc.Bind(parts[1]); e != nil {
			return e
		}
		if session {
			refs, e := st.SessionReferences(doc)
			if e != nil {
				return e
			}
			for _, sum := range refs {
				if !byMachineHash[parts[1]+":"+sum] {
					return fmt.Errorf("backup: session dependency not in captured set: %s", sum)
				}
			}
			continue
		}
		if e = doc.Rows(2, func(row f.Fields) error {
			typ, _ := f.Get[uint64](row, 253)
			if typ.Value != 0 {
				return nil
			}
			o, e := st.EntryObject(row)
			if e != nil {
				return e
			}
			path, _ := f.Get[string](row, 21)
			if path.Present && !path.Null && path.Value != "" {
				rel := filepath.ToSlash(filepath.Join("archive", parts[1], path.Value))
				entry, ok := byPath[rel]
				if !ok || entry.SHA256 != o.SHA256 || uint64(entry.Size) != o.Bytes {
					return fmt.Errorf("backup: dependency missing from captured set: %s", rel)
				}
			} else if !byMachineHash[parts[1]+":"+o.SHA256] {
				return st.ErrDependencies
			}
			return nil
		}); e != nil {
			return e
		}
		if e = doc.Rows(5, func(row f.Fields) error {
			name, _ := f.Get[string](row, 2)
			sum, _ := f.Get[[]byte](row, 3)
			if len(sum.Value) != 32 {
				return f.Corrupt
			}
			var d f.Digest
			copy(d[:], sum.Value)
			rel := "archive/" + parts[1] + "/" + name.Value
			got, ok := byPath[rel]
			if !ok || got.SHA256 != st.Hex(d) {
				rel = "archive/" + parts[1] + "/.versions/" + name.Value + "-" + st.Hex(d) + ".cbor"
				got, ok = byPath[rel]
				if !ok || got.SHA256 != st.Hex(d) {
					return fmt.Errorf("backup: session reference absent from captured set")
				}
			}
			return nil
		}); e != nil {
			return e
		}
	}
	return nil
}
