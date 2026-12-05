package capture

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/config"
	f "github.com/mohammadali-al/fleet-control-monitoring-platform/internal/evidenceformat"
	st "github.com/mohammadali-al/fleet-control-monitoring-platform/internal/evidencestore"
)

func nativeController(t *testing.T) *Controller {
	t.Helper()
	c, e := NewController(Config{DataDir: t.TempDir(), Machine: "synthetic", Storage: config.StorageConfig{StorageFormat: "fev1", PacketQueuePackets: 2}})
	if e != nil {
		t.Fatal(e)
	}
	c.diskCheck = func(string, int, int) (DiskStatus, error) { return DiskStatus{Status: DiskStatusOK}, nil }
	t.Cleanup(c.Close)
	return c
}
func nativeRecord(t *testing.T, id string, payload []byte) Record {
	t.Helper()
	r, e := BuildRecord(id, time.Date(2026, 1, 1, 1, 2, 3, 123456789, time.FixedZone("", 12600)), tcpv4(t, "192.0.2.1", "198.51.100.1", 0, 443, false, false, payload), "", DefaultTrimThreshold)
	if e != nil {
		t.Fatal(e)
	}
	r.Seq = 0
	r.Ack = 0
	r.Window = 0
	return r
}
func nativeMeta() SessionMeta {
	return SessionMeta{Command: "synthetic command", User: "test", Host: "fixture", Mode: "oneshot", StartTime: time.Date(2026, 1, 1, 0, 0, 0, 123, time.FixedZone("", 12600))}
}
func readNativeSession(t *testing.T, c *Controller, id string) *st.Document {
	t.Helper()
	d, e := st.ReadFile(context.Background(), filepath.Join(c.machineDir(), f.SessionFilename(id)), true)
	if e != nil {
		t.Fatal(e)
	}
	return d
}
func assertNoJSON(t *testing.T, root string) {
	t.Helper()
	e := filepath.WalkDir(root, func(p string, d os.DirEntry, e error) error {
		if e != nil {
			return e
		}
		if !d.IsDir() && (strings.HasSuffix(p, ".json") || strings.HasSuffix(p, ".ndjson")) {
			t.Errorf("new JSON evidence %s", p)
		}
		return nil
	})
	if e != nil {
		t.Fatal(e)
	}
}
func TestNativePresenceKnownZerosOffsetsAndTrim(t *testing.T) {
	for _, payload := range [][]byte{nil, []byte("short"), bytes.Repeat([]byte("x"), 8192)} {
		r := nativeRecord(t, "s", payload)
		v, e := NativeRecord(r)
		if e != nil {
			t.Fatal(e)
		}
		for _, k := range []uint32{7, 8, 9} {
			x, e := f.Get[uint64](v.Fields, k)
			if e != nil || !x.Present || x.Null || x.Value != 0 {
				t.Fatalf("known zero %d: %+v %v", k, x, e)
			}
		}
		a, _ := f.Get[f.Fields](v.Fields, 14)
		if !a.Present || !a.Null {
			t.Fatal("unknown attribution must be null")
		}
		ts, _ := f.Get[f.Timestamp](v.Fields, 2)
		if ts.Value.Offset != 12600 || ts.Value.Nanos != 123456789 {
			t.Fatal(ts)
		}
		head, _ := f.Get[[]byte](v.Fields, 13)
		if head.Null || !head.Present || !bytes.Equal(head.Value, r.PayloadHead) {
			t.Fatal("prefix/presence")
		}
		delete(v.Fields, 14)
		if f.ValidateRecord(v, false) == nil {
			t.Fatal("missing attribution allowed")
		}
		r.SrcIPUsed = "192.0.2.3"
		v, e = NativeRecord(r)
		if e != nil {
			t.Fatal(e)
		}
		a, _ = f.Get[f.Fields](v.Fields, 14)
		if a.Null {
			t.Fatal("known address null")
		}
	}
	udp, e := BuildRecord("s", time.Now(), udpv4(t, "192.0.2.1", "198.51.100.1", 0, 0, nil), "", 0)
	if e != nil {
		t.Fatal(e)
	}
	v, e := NativeRecord(udp)
	if e != nil {
		t.Fatal(e)
	}
	for _, k := range []uint32{7, 8, 9} {
		if _, ok := v.Fields[k]; ok {
			t.Fatal("UDP invented TCP fields")
		}
	}
	// ICMP type/code zero and absent ports are representable without JSON omission.
	r := nativeRecord(t, "icmp", nil)
	r.Protocol = ProtoICMP
	r.Src = "192.0.2.1"
	r.Dst = "198.51.100.1"
	r.Flags = "0/0"
	v, e = NativeRecord(r)
	if e != nil {
		t.Fatal(e)
	}
	ep, _ := f.Get[f.Fields](v.Fields, 4)
	if _, ok := ep.Value[2]; ok {
		t.Fatal("ICMP port invented")
	}
}
func TestNativeInterleavedSessionsOrderlyDrainZeroAndSourceFailure(t *testing.T) {
	c := nativeController(t)
	sources := map[string]*fakeSource{}
	c.newSource = func(path string, g int, l *slog.Logger) (packetSource, error) {
		if path == "fail" {
			return nil, errors.New("synthetic source failure")
		}
		return sources[path], nil
	}
	for _, id := range []string{"a", "b", "zero"} {
		var packets []capturedPacket
		for i := 0; i < 3 && id != "zero"; i++ {
			r := nativeRecord(t, id, []byte{byte(i)})
			packets = append(packets, capturedPacket{tcpv4(t, "192.0.2.1", "198.51.100.1", 1, 2, false, true, r.PayloadHead), r.Timestamp.Add(-time.Duration(i) * time.Second)})
		}
		sources[id] = newFakeSource(packets, 0)
	}
	a, e := c.CaptureWithMeta("a", "a", nativeMeta())
	if e != nil {
		t.Fatal(e)
	}
	b, e := c.CaptureWithMeta("b", "b", nativeMeta())
	if e != nil {
		t.Fatal(e)
	}
	z, e := c.CaptureWithMeta("zero", "zero", nativeMeta())
	if e != nil {
		t.Fatal(e)
	}
	var wg sync.WaitGroup
	for _, sc := range []*SessionCapture{a, b, z} {
		wg.Add(1)
		go func(sc *SessionCapture) {
			defer wg.Done()
			if _, e := sc.Stop(); e != nil {
				t.Error(e)
			}
		}(sc)
	}
	wg.Wait()
	if _, e = c.CaptureWithMeta("failed", "fail", nativeMeta()); e == nil {
		t.Fatal("source failure hidden")
	}
	for _, id := range []string{"a", "b", "zero", "failed"} {
		d := readNativeSession(t, c, id)
		count, _ := f.Get[uint64](d.Identity, 15)
		want := uint64(3)
		if id == "zero" || id == "failed" {
			want = 0
		}
		if count.Value != want {
			t.Fatalf("%s count %d want%d", id, count.Value, want)
		}
		o, e := st.SessionObject(d)
		if e != nil || !o.Final {
			t.Fatalf("not final %s: %v", id, e)
		}
		command, _ := f.Get[string](d.Identity, 7)
		if command.Value != "synthetic command" {
			t.Fatal("lost command")
		}
		drops, _ := f.Get[uint64](d.Identity, 16)
		if id == "failed" && !drops.Null {
			t.Fatal("failed source claims known zero")
		}
	}
	store, _ := st.Open(c.machineDir(), c.cfg.Machine, 1)
	inv, e := store.Inventory(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	segments := 0
	for _, o := range inv {
		if o.Kind != 1 {
			continue
		}
		segments++
		h, e := os.Open(filepath.Join(c.machineDir(), o.File))
		if e != nil {
			t.Fatal(e)
		}
		p, e := f.NewPacketReader(context.Background(), h, f.Limits{}, st.Scratch(t.TempDir()))
		if e != nil {
			t.Fatal(e)
		}
		count := 0
		for {
			_, e = p.Next()
			if e == io.EOF {
				break
			}
			if e != nil {
				t.Fatal(e)
			}
			count++
		}
		if _, e = p.Finish(); e != nil {
			t.Fatal(e)
		}
		h.Close()
		if count != 3 {
			t.Fatal(count)
		}
	}
	if segments != 2 {
		t.Fatal(segments)
	}
	assertNoJSON(t, c.machineDir())
}
func TestNativeAgeRollAndHardPhysicalBound(t *testing.T) {
	c := nativeController(t)
	n, e := newNativeSession(c, "rolling", nativeMeta())
	if e != nil {
		t.Fatal(e)
	}
	defer n.closeFiles()
	now := time.Now()
	n.now = func() time.Time { return now }
	r := nativeRecord(t, n.id, []byte("fixture"))
	for i := 0; i < 5; i++ {
		if e = n.write(r); e != nil {
			t.Fatal(e)
		}
		now = now.Add(c.cfg.Segment.MaxAge + time.Second)
		if e = n.stale(); e != nil {
			t.Fatal(e)
		}
	}
	if e = n.finish(time.Now()); e != nil {
		t.Fatal(e)
	}
	if len(n.refs) != 5 {
		t.Fatal(len(n.refs))
	}
	store, _ := st.Open(n.dir, n.machine, 1)
	objects, e := store.Inventory(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	for _, o := range objects {
		if o.Kind == 1 && o.Bytes > uint64(c.cfg.Segment.MaxBytes) {
			t.Fatal("physical overshoot")
		}
	}
	// A 16MiB native segment can admit records; index reservations cannot loop empty.
	n, e = newNativeSession(c, "size", nativeMeta())
	if e != nil {
		t.Fatal(e)
	}
	n.cfg.Segment.MaxBytes = 16 << 20
	n.cfg.Storage.BlockTargetBytes = 65536
	r = nativeRecord(t, n.id, bytes.Repeat([]byte("p"), 4096))
	for i := 0; i < 1800; i++ {
		r.Seq = uint32(i)
		if e = n.write(r); e != nil {
			t.Fatal(e)
		}
	}
	if e = n.finish(time.Now()); e != nil {
		t.Fatal(e)
	}
}
func TestNativePublicationFaultReplay(t *testing.T) {
	for _, point := range []string{"compression", "segment-write", "segment-fsync", "journal-before", "metadata-write", "metadata-fsync", "metadata-rename", "metadata-dirsync", "object-commit-before", "object-commit-after", "session-commit-before", "session-commit-after", "journal-remove"} {
		t.Run(point, func(t *testing.T) {
			c := nativeController(t)
			n, e := newNativeSession(c, "fault", nativeMeta())
			if e != nil {
				t.Fatal(e)
			}
			if e = n.write(nativeRecord(t, n.id, []byte("durable"))); e != nil {
				t.Fatal(e)
			}
			hit := false
			n.fault = func(p string) error {
				if p == point && !hit {
					hit = true
					return syscall.ENOSPC
				}
				return nil
			}
			if e = n.finish(time.Now()); e == nil || !hit {
				t.Fatalf("fault not exercised %s %v", point, e)
			}
			n.closeFiles()
			if e = RecoverNative(context.Background(), n.dir, n.machine, nil, c.log); e != nil {
				t.Fatal(e)
			}
			if e = RecoverNative(context.Background(), n.dir, n.machine, nil, c.log); e != nil {
				t.Fatal("replay not idempotent", e)
			}
			d := readNativeSession(t, c, n.id)
			o, e := st.SessionObject(d)
			if e != nil || !o.Final {
				t.Fatal("missing final recovery", e)
			}
			command, _ := f.Get[string](d.Identity, 7)
			if command.Value != "synthetic command" {
				t.Fatal("lost attribution")
			}
			assertNoJSON(t, n.dir)
		})
	}
}
func TestNativeCrashTailRecoveryAndOriginalLegacyUntouched(t *testing.T) {
	c := nativeController(t)
	n, e := newNativeSession(c, "crash", nativeMeta())
	if e != nil {
		t.Fatal(e)
	}
	r := nativeRecord(t, n.id, []byte("closed block"))
	if e = n.write(r); e != nil {
		t.Fatal(e)
	}
	if e = n.writer.FlushBlock(); e != nil {
		t.Fatal(e)
	}
	if e = n.write(r); e != nil {
		t.Fatal(e)
	}
	n.closeFiles() // abort loses the second, still-buffered record
	legacy := filepath.Join(n.dir, "legacy.json")
	original := []byte("synthetic legacy sentinel")
	if e = os.WriteFile(legacy, original, 0600); e != nil {
		t.Fatal(e)
	}
	if e = RecoverNative(context.Background(), n.dir, n.machine, nil, c.log); e != nil {
		t.Fatal(e)
	}
	d := readNativeSession(t, c, n.id)
	count, _ := f.Get[uint64](d.Identity, 15)
	if count.Value != 1 {
		t.Fatal(count)
	}
	end, _ := f.Get[f.Timestamp](d.Identity, 12)
	drop, _ := f.Get[uint64](d.Identity, 16)
	if !end.Null || !drop.Null {
		t.Fatal("recovery invented end/zero loss")
	}
	b, _ := os.ReadFile(legacy)
	if !bytes.Equal(b, original) {
		t.Fatal("legacy rewritten")
	}
}
func TestNativeDiskPauseAndKernelUncertainty(t *testing.T) {
	c := nativeController(t)
	n, e := newNativeSession(c, "loss", nativeMeta())
	if e != nil {
		t.Fatal(e)
	}
	sc := &SessionCapture{native: n}
	n.cfg.diskCheckNative = func() (DiskStatus, error) { return DiskStatus{Status: DiskStatusCritical}, nil }
	if e = sc.nativeWrite(nativeRecord(t, n.id, nil)); !errors.Is(e, ErrDiskPaused) {
		t.Fatal(e)
	}
	n.cfg.diskCheckNative = func() (DiskStatus, error) { return DiskStatus{Status: DiskStatusOK}, nil }
	if e = sc.nativeWrite(nativeRecord(t, n.id, nil)); e != nil {
		t.Fatal(e)
	}
	n.loss.Queue = 3
	n.loss.Kernel = 1
	if e = n.finish(time.Now()); e != nil {
		t.Fatal(e)
	}
	d := readNativeSession(t, c, n.id)
	drop, _ := f.Get[uint64](d.Identity, 16)
	if !drop.Null {
		t.Fatal("kernel notification counted as packet loss")
	}
	loss, _ := f.Get[f.Fields](d.Identity, lossField)
	disk, _ := f.Get[uint64](loss.Value, 3)
	queue, _ := f.Get[uint64](loss.Value, 1)
	if disk.Value != 1 || queue.Value != 3 {
		t.Fatal(loss)
	}
}
func TestNativeSharedGenerationsAdmissionAndGroups(t *testing.T) {
	shared := NewResources()
	s := config.StorageConfig{StorageFormat: "fev1", MaxActiveSessions: 2, PacketQueuePackets: 1}
	shared.Configure(s)
	first, e := NewController(Config{DataDir: t.TempDir(), Machine: "m", Storage: s, Resources: shared})
	if e != nil {
		t.Fatal(e)
	}
	second, e := NewController(Config{DataDir: first.cfg.DataDir, Machine: "m", Storage: s, Resources: shared})
	if e != nil {
		t.Fatal(e)
	}
	g1, r1, e := first.admit()
	if e != nil {
		t.Fatal(e)
	}
	done := first.Retire()
	g2, r2, e := second.admit()
	if e != nil || g1 == g2 {
		t.Fatal("group collision", g1, g2, e)
	}
	if _, _, e = second.admit(); !errors.Is(e, ErrAdmission) {
		t.Fatal(e)
	}
	select {
	case <-done:
		t.Fatal("retired active generation closed early")
	default:
	}
	r1()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("retired generation not closed")
	}
	r2()
	second.Retire()
}
func TestNativeActivationIsExplicitDurableAndIdentityBound(t *testing.T) {
	dir := t.TempDir()
	if ok, e := NativeActivated(dir, "m"); ok || e != nil {
		t.Fatal(ok, e)
	}
	os.WriteFile(filepath.Join(dir, "seg-converted.fev"), []byte("synthetic"), 0600)
	if ok, _ := NativeActivated(dir, "m"); ok {
		t.Fatal("converted object treated as proof")
	}
	if e := ActivateNative(context.Background(), dir, "m"); e != nil {
		t.Fatal(e)
	}
	if ok, e := NativeActivated(dir, "m"); !ok || e != nil {
		t.Fatal(ok, e)
	}
	if ok, e := NativeActivated(dir, "other"); ok || e == nil {
		t.Fatal("wrong machine accepted")
	}
}
func ExampleNativeRecord() {
	fmt.Println("typed native mapping preserves absence and known zero") // Output: typed native mapping preserves absence and known zero
}

func TestNativeScratchLeaseAcrossPolicyShrink(t *testing.T) {
	r := NewResources()
	old := config.StorageConfig{StorageFormat: "fev1", ScratchBudgetBytes: 64 << 20}
	r.Configure(old)
	shrunk := old
	shrunk.ScratchBudgetBytes = 16 << 20
	r.Configure(shrunk)
	if _, release, e := r.acquire(old, 0); e == nil {
		release()
		t.Fatal("old writer admitted with under-reserved scratch")
	}
	_, release, e := r.acquire(shrunk, 0)
	if e != nil {
		t.Fatal(e)
	}
	defer release()
	pool := &nativeScratchPool{max: 16 << 20}
	factory := pool.factory(t.TempDir())
	a, e := factory()
	if e != nil {
		t.Fatal(e)
	}
	defer a.Close()
	b, e := factory()
	if e != nil {
		t.Fatal(e)
	}
	defer b.Close()
	buf := make([]byte, 9<<20)
	if _, e = a.Write(buf); e != nil {
		t.Fatal(e)
	}
	if _, e = b.Write(buf); !errors.Is(e, f.LimitExceeded) {
		t.Fatal("reader and writer scratch not aggregated", e)
	}
}

func TestNativeLegacyDefaultsAndOverlapAccounting(t *testing.T) {
	root := t.TempDir()
	shared := NewResources()
	legacy, e := NewController(Config{DataDir: root, Machine: "m", Resources: shared})
	if e != nil {
		t.Fatal(e)
	}
	legacy.newSource = func(string, int, *slog.Logger) (packetSource, error) { return newFakeSource(nil, 0), nil }
	var sessions []*SessionCapture
	for i := 0; i < 5; i++ {
		sc, e := legacy.Capture(fmt.Sprintf("legacy%d", i), "fixture")
		if e != nil {
			t.Fatal("legacy concurrency reduced", e)
		}
		sessions = append(sessions, sc)
	}
	oldDone := legacy.Retire()
	native := config.StorageConfig{StorageFormat: "fev1"}
	shared.Configure(native)
	if _, release, e := shared.acquire(native, 0); e == nil {
		release()
		t.Fatal("native ignored retired legacy buffers")
	}
	for _, sc := range sessions {
		if _, e = sc.Stop(); e != nil {
			t.Fatal(e)
		}
	}
	select {
	case <-oldDone:
	case <-time.After(time.Second):
		t.Fatal("legacy watchers not retired")
	}
	_, release, e := shared.acquire(native, 0)
	if e != nil {
		t.Fatal("drained overlap still blocks native", e)
	}
	release()
}

func TestNativeSessionLossNeverDuplicatedAcrossSegments(t *testing.T) {
	c := nativeController(t)
	n, e := newNativeSession(c, "loss-roll", nativeMeta())
	if e != nil {
		t.Fatal(e)
	}
	for _, count := range []uint64{2, 5} {
		n.loss.Queue = count
		if e = n.write(nativeRecord(t, n.id, nil)); e != nil {
			t.Fatal(e)
		}
		if e = n.roll(); e != nil {
			t.Fatal(e)
		}
	}
	if e = n.finish(time.Now()); e != nil {
		t.Fatal(e)
	}
	d := readNativeSession(t, c, n.id)
	drop, _ := f.Get[uint64](d.Identity, 16)
	if drop.Null || drop.Value != 5 {
		t.Fatal("session exact total", drop)
	}
	store, _ := st.Open(n.dir, n.machine, 1)
	inv, e := store.Inventory(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	for _, o := range inv {
		if o.Kind != 1 {
			continue
		}
		row, e := store.Entry(context.Background(), o)
		if e != nil {
			t.Fatal(e)
		}
		v, _ := f.Get[uint64](row, 6)
		if !v.Null {
			t.Fatal("part falsely attributes cumulative losses", v)
		}
		h, e := os.Open(filepath.Join(n.dir, o.File))
		if e != nil {
			t.Fatal(e)
		}
		m, e := f.OpenMetadata(context.Background(), h, int64(o.Bytes), f.Limits{}, st.Scratch(t.TempDir()))
		h.Close()
		if e != nil {
			t.Fatal(e)
		}
		detail, _ := f.Get[f.Fields](m.Root, lossField)
		scope, _ := f.Get[uint64](detail.Value, 8)
		if scope.Value != 2 {
			t.Fatal("part loss scope absent")
		}
		if _, present := detail.Value[1]; present {
			t.Fatal("part contains cumulative queue count")
		}
	}
}

func TestNativeTierZeroDurableBeforeSourceAndJournalFailure(t *testing.T) {
	c := nativeController(t)
	started := false
	c.newSource = func(string, int, *slog.Logger) (packetSource, error) {
		started = true
		d := readNativeSession(t, c, "before-source")
		cmd, _ := f.Get[string](d.Identity, 7)
		if cmd.Value != "synthetic command" {
			t.Fatal("source preceded attribution")
		}
		if _, e := os.Stat(filepath.Join(c.machineDir(), nativeDir, f.SessionFilename("before-source"))); e != nil {
			t.Fatal(e)
		}
		return newFakeSource(nil, 0), nil
	}
	sc, e := c.CaptureWithMeta("before-source", "fixture", nativeMeta())
	if e != nil {
		t.Fatal(e)
	}
	if !started {
		t.Fatal("source not exercised")
	}
	if _, e = sc.Stop(); e != nil {
		t.Fatal(e)
	}
	started = false
	c.nativeFault = func(p string) error {
		if p == "metadata-fsync" {
			return syscall.ENOSPC
		}
		return nil
	}
	if _, e = c.CaptureWithMeta("journal-fail", "fixture", nativeMeta()); e == nil {
		t.Fatal("journal failure hidden")
	}
	if started {
		t.Fatal("capture started without durable journal")
	}
}

func TestNativeRepeatedRecoveryCrashUsesOneDerivedOutputAndHonorsDiskPause(t *testing.T) {
	c := nativeController(t)
	n, e := newNativeSession(c, "retry-recovery", nativeMeta())
	if e != nil {
		t.Fatal(e)
	}
	for i := 0; i < 2; i++ {
		if e = n.write(nativeRecord(t, n.id, []byte("fixture"))); e != nil {
			t.Fatal(e)
		}
	}
	if e = n.writer.FlushBlock(); e != nil {
		t.Fatal(e)
	}
	n.closeFiles()
	originalPath := filepath.Join(n.dir, nativeDir, n.tail)
	original, e := os.ReadFile(originalPath)
	if e != nil {
		t.Fatal(e)
	}
	derived := ""
	for attempt := 0; attempt < 4; attempt++ {
		loaded, e := loadNativeJournal(n.dir, n.machine, n.journal, c.log)
		if e != nil {
			t.Fatal(e)
		}
		seen := 0
		loaded.cfg.diskCheckNative = func() (DiskStatus, error) { return DiskStatus{Status: DiskStatusOK}, nil }
		loaded.fault = func(p string) error {
			if p == "recovery-record" {
				seen++
				if seen == 2 {
					return syscall.ENOSPC
				}
			}
			return nil
		}
		if e = loaded.recover(); e == nil {
			t.Fatal("recovery crash not exercised")
		}
		loaded.closeFiles()
		if derived == "" {
			derived = loaded.tail
		} else if derived != loaded.tail {
			t.Fatal("retry abandoned derived identity")
		}
		parts, e := filepath.Glob(filepath.Join(n.dir, nativeDir, "*.part"))
		if e != nil || len(parts) != 2 {
			t.Fatalf("unbounded staging %v %v", parts, e)
		}
	}
	loaded, e := loadNativeJournal(n.dir, n.machine, n.journal, c.log)
	if e != nil {
		t.Fatal(e)
	}
	loaded.cfg.diskCheckNative = func() (DiskStatus, error) { return DiskStatus{Status: DiskStatusCritical}, nil }
	if e = loaded.recover(); !errors.Is(e, ErrDiskPaused) {
		t.Fatal("recovery ignored disk guard", e)
	}
	loaded.cfg.diskCheckNative = func() (DiskStatus, error) { return DiskStatus{Status: DiskStatusOK}, nil }
	if e = loaded.recover(); e != nil {
		t.Fatal(e)
	}
	loaded.closeFiles()
	d := readNativeSession(t, c, n.id)
	nr, _ := f.Get[uint64](d.Identity, 15)
	if nr.Value != 2 {
		t.Fatal(nr)
	}
	current, _ := os.ReadFile(originalPath)
	if !bytes.Equal(current, original) {
		t.Fatal("original tail changed")
	}
}

func TestNativeTailIdentityMismatchLeavesJournalAndSourceUntouched(t *testing.T) {
	c := nativeController(t)
	n, e := newNativeSession(c, "wrong-id", nativeMeta())
	if e != nil {
		t.Fatal(e)
	}
	if e = n.write(nativeRecord(t, n.id, nil)); e != nil {
		t.Fatal(e)
	}
	n.writer.FlushBlock()
	n.closeFiles()
	other, e := newNativeSession(c, "other-id", nativeMeta())
	if e != nil {
		t.Fatal(e)
	}
	if e = other.write(nativeRecord(t, n.id, nil)); e != nil {
		t.Fatal(e)
	}
	other.writer.FlushBlock()
	other.closeFiles()
	path := filepath.Join(n.dir, nativeDir, n.tail)
	wrong, _ := os.ReadFile(filepath.Join(other.dir, nativeDir, other.tail))
	os.WriteFile(path, wrong, 0640)
	journal, _ := os.ReadFile(n.journal)
	loaded, e := loadNativeJournal(n.dir, n.machine, n.journal, c.log)
	if e != nil {
		t.Fatal(e)
	}
	if e = loaded.recover(); e == nil {
		t.Fatal("wrong unfinished identity accepted")
	}
	after, _ := os.ReadFile(n.journal)
	body, _ := os.ReadFile(path)
	if !bytes.Equal(after, journal) || !bytes.Equal(body, wrong) {
		t.Fatal("mismatch recovery mutated source")
	}
}
func TestNativeSessionPointerIndexCrashReplaysExactGeneration(t *testing.T) {
	c := nativeController(t)
	n, e := newNativeSession(c, "pointer-crash", nativeMeta())
	if e != nil {
		t.Fatal(e)
	}
	if e = n.write(nativeRecord(t, n.id, nil)); e != nil {
		t.Fatal(e)
	}
	if e = n.roll(); e != nil {
		t.Fatal(e)
	}
	manifest := filepath.Join(n.dir, st.ManifestName)
	previous, _ := os.ReadFile(manifest)
	n.fault = func(p string) error {
		if p == "journal-remove" {
			return syscall.EIO
		}
		return nil
	}
	if e = n.finish(time.Now()); e == nil {
		t.Fatal("fault not exercised")
	}
	before := readNativeSession(t, c, n.id)
	want, e := st.SessionObject(before)
	if e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(manifest, previous, 0640); e != nil {
		t.Fatal(e)
	}
	if e = RecoverNative(context.Background(), n.dir, n.machine, nil, c.log); e != nil {
		t.Fatal(e)
	}
	after := readNativeSession(t, c, n.id)
	got, e := st.SessionObject(after)
	if e != nil || got != want {
		t.Fatal("replay changed finalized session", got, want, e)
	}
	store, _ := st.Open(n.dir, n.machine, 1)
	needed, e := store.Needs(context.Background(), []st.Object{got})
	if e != nil || needed[got.Key()] {
		t.Fatal("index reference not repaired", needed, e)
	}
}

func TestNativeOperationalRecoveryFailureRetainsValidSourceForRetry(t *testing.T) {
	c := nativeController(t)
	n, e := newNativeSession(c, "scratch-retry", nativeMeta())
	if e != nil {
		t.Fatal(e)
	}
	if e = n.write(nativeRecord(t, n.id, []byte("valid"))); e != nil {
		t.Fatal(e)
	}
	if e = n.writer.FlushBlock(); e != nil {
		t.Fatal(e)
	}
	n.closeFiles()
	source := filepath.Join(n.dir, nativeDir, n.tail)
	before, _ := os.ReadFile(source)
	loaded, e := loadNativeJournal(n.dir, n.machine, n.journal, c.log)
	if e != nil {
		t.Fatal(e)
	}
	loaded.fault = func(p string) error {
		if p == "scratch-write" {
			return syscall.ENOSPC
		}
		return nil
	}
	if e = loaded.recover(); !errors.Is(e, syscall.ENOSPC) {
		t.Fatal("operational failure swallowed", e)
	}
	loaded.closeFiles()
	if _, e = os.Stat(n.journal); e != nil {
		t.Fatal("retry journal removed", e)
	}
	after, _ := os.ReadFile(source)
	if !bytes.Equal(before, after) {
		t.Fatal("source changed")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if e = RecoverNative(ctx, n.dir, n.machine, nil, c.log); !errors.Is(e, context.Canceled) {
		t.Fatal("recovery ignored cancellation", e)
	}
	if e = RecoverNative(context.Background(), n.dir, n.machine, nil, c.log); e != nil {
		t.Fatal(e)
	}
	d := readNativeSession(t, c, n.id)
	nr, _ := f.Get[uint64](d.Identity, 15)
	if nr.Value != 1 {
		t.Fatal(nr)
	}
}
