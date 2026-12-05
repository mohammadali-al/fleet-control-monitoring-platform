package evidencestore_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	f "github.com/mohammadali-al/fleet-control-monitoring-platform/internal/evidenceformat"
	st "github.com/mohammadali-al/fleet-control-monitoring-platform/internal/evidencestore"
	fx "github.com/mohammadali-al/fleet-control-monitoring-platform/internal/evidencestore/testfixture"
)

func cp(t *testing.T, src, p string) {
	t.Helper()
	b, e := os.ReadFile(src)
	if e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(p, b, 0640); e != nil {
		t.Fatal(e)
	}
}
func TestOpaqueStorePublicationGenerationAndMultiplicity(t *testing.T) {
	ctx := context.Background()
	source := t.TempDir()
	dest := t.TempDir()
	o, row := fx.Segment(t, source, "m", "s", 1, []byte("synthetic"))
	fx.Manifest(t, source, "m", []f.Fields{row})
	store, e := st.Open(dest, "m", 2)
	if e != nil {
		t.Fatal(e)
	}
	doc := fx.Session(t, source, "m", "s", 1, false, []st.Object{o, o})
	sd, e := st.ReadFile(ctx, filepath.Join(source, f.SessionFilename("s")), true)
	if e != nil {
		t.Fatal(e)
	}
	session, e := st.SessionObject(sd)
	if e != nil {
		t.Fatal(e)
	}
	part, _ := store.Partial(session)
	cp(t, filepath.Join(source, session.File), part)
	if e = store.CommitSession(ctx, session, part); e != st.ErrDependencies {
		t.Fatalf("publication before object: %v", e)
	}
	op, _ := store.Partial(o)
	cp(t, filepath.Join(source, o.File), op)
	if e = store.CommitObject(ctx, o, op, row); e != nil {
		t.Fatal(e)
	}
	if e = store.CommitSession(ctx, session, part); e != nil {
		t.Fatal(e)
	}
	refs, e := st.SessionReferences(doc)
	if e != nil || len(refs) != 2 || refs[0] != refs[1] {
		t.Fatal(refs, e)
	}
	// A later finalized generation is durable; replay works, regression/conflict fail
	fx.Session(t, source, "m", "s", 2, true, []st.Object{o, o})
	sd, e = st.ReadFile(ctx, filepath.Join(source, session.File), true)
	if e != nil {
		t.Fatal(e)
	}
	final, _ := st.SessionObject(sd)
	fp, _ := store.Partial(final)
	cp(t, filepath.Join(source, final.File), fp)
	if e = store.CommitSession(ctx, final, fp); e != nil {
		t.Fatal(e)
	}
	again, _ := st.Open(dest, "m", 2)
	if e = again.CommitSession(ctx, session, part); e != st.ErrConflict {
		t.Fatalf("regression after restart: %v", e)
	}
	if e = again.CommitSession(ctx, final, fp); e != nil {
		t.Fatal(e)
	}
	if e = st.Verify(ctx, filepath.Join(source, o.File), o, "other"); e == nil {
		t.Fatal("wrong machine accepted")
	}
	p, _ := store.ObjectPath(ctx, o)
	b, _ := os.ReadFile(p)
	b[f.HeaderSize+f.FrameSize] ^= 1
	os.WriteFile(p, b, 0640)
	if e = st.Verify(ctx, p, o, "m"); e == nil {
		t.Fatal("corruption accepted")
	}
}
func TestInventoryPaginationBeyond1024(t *testing.T) {
	dir := t.TempDir()
	rows := []f.Fields{}
	for i := 0; i < 1031; i++ {
		d := sha256.Sum256([]byte(fmt.Sprint(i)))
		rows = append(rows, fx.Fields(t, map[uint32]any{2: fmt.Sprintf("seg-%d.fev", i), 3: d, 4: uint64(1), 12: d, 13: uint64(2), 253: uint64(0)}))
	}
	fx.Manifest(t, dir, "m", rows)
	store, _ := st.Open(dir, "m", 1)
	seen := map[string]bool{}
	cursor := ""
	pages := 0
	for {
		v, next, e := store.InventoryPage(context.Background(), cursor, 1024)
		if e != nil {
			t.Fatal(e)
		}
		if len(v) > 1024 {
			t.Fatal("oversize")
		}
		pages++
		for _, o := range v {
			if o.Kind == 1 {
				if seen[o.ID] {
					t.Fatal("duplicate")
				}
				seen[o.ID] = true
			}
		}
		if next == "" {
			break
		}
		cursor = next
	}
	if pages != 2 || len(seen) != 1031 {
		t.Fatal(pages, len(seen))
	}
}
func TestTrustedAncestorAndUntrustedChildSymlinks(t *testing.T) {
	base := t.TempDir()
	real := filepath.Join(base, "real")
	os.Mkdir(real, 0750)
	alias := filepath.Join(base, "alias")
	if e := os.Symlink(real, alias); e != nil {
		t.Skip(e)
	}
	s, e := st.Open(filepath.Join(alias, "root"), "m", 2)
	if e != nil {
		t.Fatal(e)
	}
	os.Symlink(base, filepath.Join(s.Root, "escape"))
	if _, e = s.Path("escape/stolen"); e == nil {
		t.Fatal("child symlink accepted")
	}
	if _, e = s.Path("../escape"); e == nil {
		t.Fatal("traversal accepted")
	}
}
func TestDocumentFooterAndDigestBinding(t *testing.T) {
	dir := t.TempDir()
	fx.Manifest(t, dir, "m", nil)
	p := filepath.Join(dir, st.ManifestName)
	data, _ := os.ReadFile(p)
	sum := sha256.Sum256(data)
	o := st.Object{Kind: 3, ID: st.Hex(f.MachineID("m")), SHA256: st.Hex(sum), Bytes: uint64(len(data)), File: st.ManifestName}
	if e := st.Verify(context.Background(), p, o, "m"); e != nil {
		t.Fatal(e)
	}
	for _, cut := range []int{1, 64, len(data) - 1} {
		if _, e := st.ReadDocument(context.Background(), bytes.NewReader(data[:cut]), false); e == nil {
			t.Fatal("truncated accepted", cut)
		}
	}
	bad := o
	bad.SHA256 = st.Hex(sha256.Sum256([]byte("wrong")))
	if e := st.Verify(context.Background(), p, bad, "m"); e == nil {
		t.Fatal("wrong offered digest accepted")
	}
}

func TestSessionReplayRepairsInterruptedIndexAndEntryClaims(t *testing.T) {
	ctx := context.Background()
	source := t.TempDir()
	o, row := fx.Segment(t, source, "m", "s", 1, []byte("fixture"))
	store, _ := st.Open(t.TempDir(), "m", 2)
	part, _ := store.Partial(o)
	cp(t, filepath.Join(source, o.File), part)
	for _, key := range []uint32{5, 16} {
		bad := row.Clone()
		if key == 5 {
			bad.Set(key, uint64(99))
		} else {
			bad.Set(key, make([]byte, 32))
		}
		if e := store.CommitObject(ctx, o, part, bad); e == nil {
			t.Fatal("contradictory entry accepted", key)
		}
	}
	if e := store.CommitObject(ctx, o, part, row); e != nil {
		t.Fatal(e)
	}
	before, _ := os.ReadFile(filepath.Join(store.Root, st.ManifestName))
	fx.Session(t, source, "m", "s", 1, true, []st.Object{o})
	doc, _ := st.ReadFile(ctx, filepath.Join(source, f.SessionFilename("s")), true)
	session, _ := st.SessionObject(doc)
	sp, _ := store.Partial(session)
	cp(t, filepath.Join(source, session.File), sp)
	if e := store.CommitSession(ctx, session, sp); e != nil {
		t.Fatal(e)
	}
	os.WriteFile(filepath.Join(store.Root, st.ManifestName), before, 0640)
	need, e := store.Need(ctx, session)
	if e != nil || !need {
		t.Fatal("uncommitted metadata was ack eligible", need, e)
	}
	if e = store.CommitSession(ctx, session, sp); e != nil {
		t.Fatal(e)
	}
	need, e = store.Need(ctx, session)
	if e != nil || need {
		t.Fatal("replay did not repair manifest", need, e)
	}
	bad := row.Clone()
	bad.Set(5, uint64(0))
	cp(t, filepath.Join(source, o.File), part)
	if e = store.CommitObject(ctx, o, part, bad); e == nil {
		t.Fatal("replay accepted contradictory entry")
	}
}

func TestSharedMixedSegmentPerSessionCountsAndWrongAttribution(t *testing.T) {
	ctx := context.Background()
	source := t.TempDir()
	o, row := fx.SegmentSessions(t, source, "m", []string{"S1", "S2", "S1"}, 4, []byte("mixed packet"))
	store, _ := st.Open(t.TempDir(), "m", 2)
	part, _ := store.Partial(o)
	cp(t, filepath.Join(source, o.File), part)
	if e := store.CommitObject(ctx, o, part, row); e != nil {
		t.Fatal(e)
	}
	for id, count := range map[string]uint64{"S1": 2, "S2": 1, "wrong": 1} {
		doc := fx.Session(t, source, "m", id, 1, true, []st.Object{o})
		doc.Identity.Set(15, count)
		doc.Pages[0].Set(3, []f.Fields{doc.Identity})
		fx.Write(t, source, doc)
		sd, e := st.ReadFile(ctx, filepath.Join(source, f.SessionFilename(id)), true)
		if e != nil {
			t.Fatal(e)
		}
		session, e := st.SessionObject(sd)
		if e != nil {
			t.Fatal(e)
		}
		sp, _ := store.Partial(session)
		cp(t, filepath.Join(source, session.File), sp)
		e = store.CommitSession(ctx, session, sp)
		if id == "wrong" {
			if e == nil {
				t.Fatal("same-machine wrong session reference accepted")
			}
		} else if e != nil {
			t.Fatalf("valid mixed membership %s=%d: %v", id, count, e)
		}
	}
}

func TestOldSourceManifestResolvesImmutableSessionVersion(t *testing.T) {
	ctx := context.Background()
	source := t.TempDir()
	o, row := fx.Segment(t, source, "m", "s", 1, []byte("fixture"))
	store, _ := st.Open(t.TempDir(), "m", 2)
	op, _ := store.Partial(o)
	cp(t, filepath.Join(source, o.File), op)
	if e := store.CommitObject(ctx, o, op, row); e != nil {
		t.Fatal(e)
	}
	var oldManifest []byte
	var oldObject st.Object
	for gen := uint64(1); gen <= 2; gen++ {
		fx.Session(t, source, "m", "s", gen, gen == 2, []st.Object{o})
		doc, _ := st.ReadFile(ctx, filepath.Join(source, f.SessionFilename("s")), true)
		so, _ := st.SessionObject(doc)
		part, _ := store.Partial(so)
		cp(t, filepath.Join(source, so.File), part)
		if e := store.CommitSession(ctx, so, part); e != nil {
			t.Fatal(e)
		}
		if gen == 1 {
			d := fx.Manifest(t, source, "m", []f.Fields{row})
			sum, _ := f.ParseDigest(so.SHA256)
			id, _ := f.ParseDigest(so.ID)
			ref := fx.Fields(t, map[uint32]any{1: so.Session, 2: so.File, 3: sum, 4: so.Bytes, 5: so.Generation, 6: id})
			d.Identity.Set(9, map[uint32]any{1: uint64(1), 2: uint64(2)})
			d.Pages[0].Set(3, []f.Fields{d.Identity})
			d.Pages = append(d.Pages, fx.Fields(t, map[uint32]any{1: uint64(5), 2: uint64(2), 3: []f.Fields{ref}}))
			fx.Write(t, source, d)
			oldManifest, _ = os.ReadFile(filepath.Join(source, st.ManifestName))
			sumAll := sha256.Sum256(oldManifest)
			oldObject = st.Object{Kind: 3, ID: st.Hex(f.MachineID("m")), SHA256: st.Hex(sumAll), Bytes: uint64(len(oldManifest)), File: st.ManifestName}
		}
	}
	part, _ := store.Partial(oldObject)
	os.WriteFile(part, oldManifest, 0640)
	if e := store.ImportManifest(ctx, oldObject, part); e != nil {
		t.Fatal("valid old source manifest rejected after current generation2", e)
	}
	current, e := st.ReadFile(ctx, filepath.Join(store.Root, f.SessionFilename("s")), true)
	if e != nil {
		t.Fatal(e)
	}
	native, _ := st.SessionObject(current)
	if native.Generation != 2 {
		t.Fatal("old source manifest regressed current session")
	}
}

func TestConcurrentSessionPublicationPreservesFreshIndexAfterNeedsSnapshot(t *testing.T) {
	ctx := context.Background()
	source := t.TempDir()
	dest := t.TempDir()
	store, _ := st.Open(dest, "m", 2)
	var offers []st.Object
	var parts []string
	for _, id := range []string{"first", "second"} {
		fx.Session(t, source, "m", id, 1, true, nil)
		d, e := st.ReadFile(ctx, filepath.Join(source, f.SessionFilename(id)), true)
		if e != nil {
			t.Fatal(e)
		}
		o, e := st.SessionObject(d)
		if e != nil {
			t.Fatal(e)
		}
		p, _ := store.Partial(o)
		cp(t, filepath.Join(source, o.File), p)
		offers = append(offers, o)
		parts = append(parts, p)
	}
	snapshot, e := store.Needs(ctx, offers)
	if e != nil || !snapshot[offers[0].Key()] || !snapshot[offers[1].Key()] {
		t.Fatal(snapshot, e)
	}
	errs := make(chan error, 2)
	for i, o := range offers {
		go func(i int, o st.Object) {
			other, e := st.Open(dest, "m", 2)
			if e == nil {
				e = other.CommitSession(ctx, o, parts[i])
			}
			errs <- e
		}(i, o)
	}
	for range offers {
		if e := <-errs; e != nil {
			t.Fatal(e)
		}
	}
	snapshot, e = store.Needs(ctx, offers)
	if e != nil || snapshot[offers[0].Key()] || snapshot[offers[1].Key()] {
		t.Fatal("publication lost concurrent session/index", snapshot, e)
	}
}

type gatedContext struct {
	context.Context
	calls            atomic.Int64
	at               int64
	entered, release chan struct{}
}

func (c *gatedContext) Err() error {
	if c.calls.Add(1) == c.at {
		close(c.entered)
		<-c.release
	}
	return nil
}
func TestNeedsReleasesSnapshotLockBeforeOpaqueHash(t *testing.T) {
	ctx := context.Background()
	source := t.TempDir()
	o, row := fx.Segment(t, source, "m", "s", 1, []byte("fixture"))
	store, _ := st.Open(t.TempDir(), "m", 2)
	part, _ := store.Partial(o)
	cp(t, filepath.Join(source, o.File), part)
	if e := store.CommitObject(ctx, o, part, row); e != nil {
		t.Fatal(e)
	}
	counter := &gatedContext{Context: ctx}
	if _, e := store.Needs(counter, nil); e != nil {
		t.Fatal(e)
	}
	gate := &gatedContext{Context: ctx, at: counter.calls.Load() + 1, entered: make(chan struct{}), release: make(chan struct{})}
	checked := make(chan error, 1)
	defer func() {
		close(gate.release)
		select {
		case e := <-checked:
			if e != nil {
				t.Error(e)
			}
		case <-time.After(time.Second):
			t.Error("hash worker did not exit")
		}
	}()
	go func() { _, e := store.Needs(gate, []st.Object{o}); checked <- e }()
	select {
	case <-gate.entered:
	case <-time.After(time.Second):
		t.Fatal("hash did not reach deterministic gate")
	}
	fx.Session(t, source, "m", "independent", 1, true, nil)
	d, e := st.ReadFile(ctx, filepath.Join(source, f.SessionFilename("independent")), true)
	if e != nil {
		t.Fatal(e)
	}
	session, e := st.SessionObject(d)
	if e != nil {
		t.Fatal(e)
	}
	sp, _ := store.Partial(session)
	cp(t, filepath.Join(source, session.File), sp)
	published := make(chan error, 1)
	go func() { published <- store.CommitSession(ctx, session, sp) }()
	select {
	case e := <-published:
		if e != nil {
			t.Fatal(e)
		}
	case <-time.After(time.Second):
		t.Fatal("opaque hash held manifest publication lock")
	}
}
