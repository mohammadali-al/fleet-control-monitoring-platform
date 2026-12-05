package backup

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	f "github.com/mohammadali-al/fleet-control-monitoring-platform/internal/evidenceformat"
	st "github.com/mohammadali-al/fleet-control-monitoring-platform/internal/evidencestore"
	fx "github.com/mohammadali-al/fleet-control-monitoring-platform/internal/evidencestore/testfixture"
)

func installBinaryFixture(t *testing.T, base string) (*st.Store, st.Object) {
	t.Helper()
	src := t.TempDir()
	o, row := fx.Segment(t, src, "binary", "S", 1, []byte("synthetic poison bytes"))
	o, row = fx.PoisonPacket(t, src, o, row)
	fx.Manifest(t, src, "binary", []f.Fields{row})
	store, e := st.Open(filepath.Join(base, "archive", "binary"), "binary", 2)
	if e != nil {
		t.Fatal(e)
	}
	p, _ := store.Partial(o)
	b, _ := os.ReadFile(filepath.Join(src, o.File))
	os.WriteFile(p, b, 0640)
	if e = store.CommitObject(context.Background(), o, p, row); e != nil {
		t.Fatal(e)
	}
	fx.Session(t, src, "binary", "S", 1, true, []st.Object{o})
	doc, e := st.ReadFile(context.Background(), filepath.Join(src, f.SessionFilename("S")), true)
	if e != nil {
		t.Fatal(e)
	}
	session, e := st.SessionObject(doc)
	if e != nil {
		t.Fatal(e)
	}
	p, _ = store.Partial(session)
	b, _ = os.ReadFile(filepath.Join(src, session.File))
	os.WriteFile(p, b, 0640)
	if e = store.CommitSession(context.Background(), session, p); e != nil {
		t.Fatal(e)
	}
	return store, o
}
func TestOpaqueBinaryBackupRestoreRepairsRemoteAndPreservesPrivateModes(t *testing.T) {
	e := newEnv(t, false)
	store, o := installBinaryFixture(t, e.dir)
	e.add()
	e.backup()
	p, _ := store.ObjectPath(context.Background(), o)
	rel, _ := filepath.Rel(e.dir, p)
	remote := e.tg.remoteFile(filepath.ToSlash(rel))
	for _, corruption := range []string{"missing", "corrupt"} {
		if corruption == "missing" {
			os.Remove(remote)
		} else {
			os.WriteFile(remote, []byte("CORRUPT"), 0640)
		}
		if _, err := e.svc.BackupNow(context.Background()); err != nil {
			t.Fatal(err)
		}
		if got := read(t, remote); sum(got) != o.SHA256 {
			t.Fatal("index skip trusted absent/corrupt bytes")
		}
	}
	dest := t.TempDir()
	res, err := e.svc.Restore(context.Background(), RestoreOptions{Dest: dest})
	if err != nil {
		t.Fatalf("restore: %+v %v", res, err)
	}
	restored := filepath.Join(dest, rel)
	if sum(read(t, restored)) != o.SHA256 {
		t.Fatal("opaque bytes changed")
	}
	h, _ := os.Open(restored)
	reader, err := f.NewPacketReader(context.Background(), h, f.Limits{}, st.Scratch(t.TempDir()))
	if err == nil {
		_, err = reader.Finish()
		reader.Close()
	}
	h.Close()
	if err == nil {
		t.Fatal("poison unexpectedly decodes")
	}
	key, _ := os.Stat(filepath.Join(dest, "ca", "ca.key"))
	dir, _ := os.Stat(filepath.Join(dest, "ca"))
	if key.Mode().Perm() != 0600 || dir.Mode().Perm() != 0700 {
		t.Fatal("private mode regression", key.Mode(), dir.Mode())
	}
	for _, name := range []string{st.ManifestName, f.SessionFilename("S")} {
		a, _ := os.ReadFile(filepath.Join(store.Root, name))
		b, _ := os.ReadFile(filepath.Join(dest, "archive", "binary", name))
		if string(a) != string(b) {
			t.Fatal("metadata bytes changed", name)
		}
	}
	t.Log("opaque poison ingest/backup/restore: packet decoder must fail; all bytes preserved")
}
func TestCapturedSetRejectsConcurrentNewDirectoryReference(t *testing.T) {
	e := newEnv(t, false)
	store, _ := installBinaryFixture(t, e.dir)
	mutated := false
	files, errs := e.svc.scanWithHook(func(p string) {
		if mutated || p != filepath.Join(store.Root, st.ManifestName) {
			return
		}
		mutated = true
		src := t.TempDir()
		o, row := fx.Segment(t, src, "binary", "another-session", 2, []byte("new synthetic packet"))
		part, _ := store.Partial(o)
		b, _ := os.ReadFile(filepath.Join(src, o.File))
		os.WriteFile(part, b, 0640)
		if err := store.CommitObject(context.Background(), o, part, row); err != nil {
			t.Fatal(err)
		}
	})
	if len(errs) != 0 {
		t.Fatal(errs)
	}
	if !mutated {
		t.Fatal("hook missed manifest")
	}
	if err := validateCapturedSet(context.Background(), e.dir, files); err == nil {
		t.Fatal("captured set accepted reference to directory absent from walk")
	}
}
func TestBackupRejectsMisnamedAndContradictoryNativeSession(t *testing.T) {
	e := newEnv(t, false)
	store, _ := installBinaryFixture(t, e.dir)
	p := filepath.Join(store.Root, f.SessionFilename("S"))
	wrong := "archive/binary/session-wrong.cbor"
	if err := validateBinaryMetadata(context.Background(), e.dir, wrong, p); err == nil {
		t.Fatal("wrong filename accepted")
	}
	doc, err := st.ReadFile(context.Background(), p, true)
	if err != nil {
		t.Fatal(err)
	}
	doc.Identity.Set(st.NativeSessionState, map[uint32]any{1: uint64(999), 2: true})
	doc.Pages[0].Set(3, []f.Fields{doc.Identity})
	bad := filepath.Join(t.TempDir(), "bad.cbor")
	if err = st.Atomic(context.Background(), bad, func(w io.Writer) error { _, err := doc.Write(context.Background(), w); return err }); err != nil {
		t.Fatal(err)
	}
	if err = validateBinaryMetadata(context.Background(), e.dir, "archive/binary/"+f.SessionFilename("S"), bad); err == nil {
		t.Fatal("contradictory generation accepted")
	}
	for _, entry := range mustFiles(t, filepath.Join(store.Root, ".versions")) {
		if !strings.HasSuffix(entry.Name(), ".cbor") {
			continue
		}
		rel := "archive/binary/.versions/" + entry.Name()
		if err = validateBinaryMetadata(context.Background(), e.dir, rel, filepath.Join(store.Root, ".versions", entry.Name())); err != nil {
			t.Fatal("legitimate immutable version rejected", err)
		}
	}
}
func mustFiles(t *testing.T, p string) []os.DirEntry {
	t.Helper()
	v, e := os.ReadDir(p)
	if e != nil {
		t.Fatal(e)
	}
	return v
}

func TestFlatWorkerBinaryLayoutBackupRestore(t *testing.T) {
	e := newEnv(t, false)
	root := filepath.Join(e.dir, "archive", "flat")
	o, row := fx.Segment(t, root, "flat", "S", 1, []byte("flat worker fixture"))
	fx.Manifest(t, root, "flat", []f.Fields{row})
	fx.Session(t, root, "flat", "S", 1, true, []st.Object{o})
	e.add()
	e.backup()
	dest := t.TempDir()
	if _, err := e.svc.Restore(context.Background(), RestoreOptions{Dest: dest}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{st.ManifestName, f.SessionFilename("S"), o.File} {
		a, _ := os.ReadFile(filepath.Join(root, name))
		b, err := os.ReadFile(filepath.Join(dest, "archive", "flat", name))
		if err != nil || string(a) != string(b) {
			t.Fatal("flat worker bytes changed", name, err)
		}
	}
}
