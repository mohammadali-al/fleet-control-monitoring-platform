//go:build linux || darwin

package capture

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"syscall"
	"testing"
	"time"

	f "github.com/mohammadali-al/fleet-control-monitoring-platform/internal/evidenceformat"
	st "github.com/mohammadali-al/fleet-control-monitoring-platform/internal/evidencestore"
)

// Fixture-only cache restamp. Production never treats chmod/copy/restore as a
// verification proof. Here chmod makes old packet reads fail; updating only the
// stat cache isolates that I/O spy from the expected stat-change rejection.
func stampNativeReceiptFixture(t *testing.T, dir string, o st.Object) {
	t.Helper()
	path := filepath.Join(dir, ".native-receipts", o.ID+"-"+o.SHA256+".cbor")
	b, e := os.ReadFile(path)
	if e != nil {
		t.Fatal(e)
	}
	receipt, e := f.DecodeFields(b)
	if e != nil {
		t.Fatal(e)
	}
	info, e := os.Stat(filepath.Join(dir, o.File))
	if e != nil {
		t.Fatal(e)
	}
	raw := reflect.Indirect(reflect.ValueOf(info.Sys()))
	change := raw.FieldByName("Ctim")
	if !change.IsValid() {
		change = raw.FieldByName("Ctimespec")
	}
	mtime, e := f.FromTime(info.ModTime())
	if e != nil {
		t.Fatal(e)
	}
	stamp, e := f.NewFields(map[uint32]any{1: raw.FieldByName("Dev").Convert(reflect.TypeOf(uint64(0))).Uint(), 2: raw.FieldByName("Ino").Uint(), 3: info.Size(), 4: mtime, 5: change.FieldByName("Sec").Int(), 6: change.FieldByName("Nsec").Int(), 7: uint64(info.Mode())})
	if e != nil {
		t.Fatal(e)
	}
	if e = receipt.Set(4, stamp); e != nil {
		t.Fatal(e)
	}
	b, e = f.EncodeFields(receipt)
	if e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(path, b, 0640); e != nil {
		t.Fatal(e)
	}
}
func TestNativeMultirollAndStartupReplayNeverReadClosedBodies(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permission read spy requires unprivileged user")
	}
	c := nativeController(t)
	n, e := newNativeSession(c, "closed-read-spy", nativeMeta())
	if e != nil {
		t.Fatal(e)
	}
	store, _ := st.Open(n.dir, n.machine, 1)
	var sealed []st.Object
	for i := 0; i < 3; i++ {
		if e = n.write(nativeRecord(t, n.id, []byte("synthetic"))); e != nil {
			t.Fatal(e)
		}
		if e = n.roll(); e != nil {
			t.Fatalf("roll%d read a closed body: %v", i, e)
		}
		objects, e := store.Inventory(context.Background())
		if e != nil {
			t.Fatal(e)
		}
		for _, o := range objects {
			if o.Kind != 1 {
				continue
			}
			known := false
			for _, old := range sealed {
				if old.ID == o.ID {
					known = true
				}
			}
			if known {
				continue
			}
			path := filepath.Join(n.dir, o.File)
			if e = os.Chmod(path, 0); e != nil {
				t.Fatal(e)
			}
			t.Cleanup(func() { _ = os.Chmod(path, 0640) })
			stampNativeReceiptFixture(t, n.dir, o)
			if _, e = os.ReadFile(path); !os.IsPermission(e) {
				t.Fatal("body-read spy not armed", e)
			}
			sealed = append(sealed, o)
		}
	}
	previous, _ := os.ReadFile(filepath.Join(n.dir, st.ManifestName))
	n.fault = func(p string) error {
		if p == "journal-remove" {
			return syscall.EIO
		}
		return nil
	}
	if e = n.finish(time.Now()); e == nil {
		t.Fatal("journal-removal fault not exercised")
	}
	before := readNativeSession(t, c, n.id)
	if e = os.WriteFile(filepath.Join(n.dir, st.ManifestName), previous, 0640); e != nil {
		t.Fatal(e)
	}
	if e = RecoverNative(context.Background(), n.dir, n.machine, nil, c.log); e != nil {
		t.Fatal("startup replay read closed packet body", e)
	}
	after := readNativeSession(t, c, n.id)
	if before.Digest != after.Digest {
		t.Fatal("replay changed finalized session")
	}
}
func TestNativeMissingOrChangedReceiptIsRetryableAndNonmutating(t *testing.T) {
	for _, kind := range []string{"missing", "changed-stat"} {
		t.Run(kind, func(t *testing.T) {
			c := nativeController(t)
			n, e := newNativeSession(c, "receipt-retry", nativeMeta())
			if e != nil {
				t.Fatal(e)
			}
			if e = n.write(nativeRecord(t, n.id, nil)); e != nil {
				t.Fatal(e)
			}
			if e = n.roll(); e != nil {
				t.Fatal(e)
			}
			store, _ := st.Open(n.dir, n.machine, 1)
			inv, e := store.Inventory(context.Background())
			if e != nil {
				t.Fatal(e)
			}
			var object st.Object
			for _, o := range inv {
				if o.Kind == 1 {
					object = o
				}
			}
			receipt := filepath.Join(n.dir, ".native-receipts", object.ID+"-"+object.SHA256+".cbor")
			original, e := os.ReadFile(receipt)
			if e != nil {
				t.Fatal(e)
			}
			if kind == "missing" {
				os.Remove(receipt)
			} else {
				p := filepath.Join(n.dir, object.File)
				info, _ := os.Stat(p)
				os.Chtimes(p, info.ModTime(), info.ModTime().Add(time.Second))
			}
			before, _ := os.ReadFile(n.journal)
			manifest, _ := os.ReadFile(filepath.Join(n.dir, st.ManifestName))
			session, _ := os.ReadFile(filepath.Join(n.dir, f.SessionFilename(n.id)))
			if e = RecoverNative(context.Background(), n.dir, n.machine, nil, c.log); !errors.Is(e, st.ErrNativeReceipt) {
				t.Fatal("cache mismatch not explicit retryable", e)
			}
			a, _ := os.ReadFile(n.journal)
			m, _ := os.ReadFile(filepath.Join(n.dir, st.ManifestName))
			s, _ := os.ReadFile(filepath.Join(n.dir, f.SessionFilename(n.id)))
			if !bytes.Equal(a, before) || !bytes.Equal(m, manifest) || !bytes.Equal(s, session) {
				t.Fatal("receipt failure changed publication/journal")
			}
			// An explicitly invoked synthetic full verification permits refreshing the
			// fixture cache; no startup path performs this revalidation automatically.
			if e = st.Verify(context.Background(), filepath.Join(n.dir, object.File), object, n.machine); e != nil {
				t.Fatal(e)
			}
			if e = os.WriteFile(receipt, original, 0640); e != nil {
				t.Fatal(e)
			}
			stampNativeReceiptFixture(t, n.dir, object)
			if e = RecoverNative(context.Background(), n.dir, n.machine, nil, c.log); e != nil {
				t.Fatal("explicitly revalidated fixture did not recover", e)
			}
		})
	}
}

func TestNativeReceiptWriteFailureAfterObjectPublicationReplays(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permission fault requires unprivileged user")
	}
	c := nativeController(t)
	n, e := newNativeSession(c, "receipt-write-fault", nativeMeta())
	if e != nil {
		t.Fatal(e)
	}
	if e = n.write(nativeRecord(t, n.id, []byte("pending"))); e != nil {
		t.Fatal(e)
	}
	dir := filepath.Join(n.dir, ".native-receipts")
	if e = os.Mkdir(dir, 0500); e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0750) })
	if e = n.finish(time.Now()); !os.IsPermission(e) {
		t.Fatal("receipt write fault not exercised", e)
	}
	n.closeFiles()
	store, _ := st.Open(n.dir, n.machine, 1)
	inv, e := store.Inventory(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	objects := 0
	for _, o := range inv {
		if o.Kind == 1 {
			objects++
		}
	}
	if objects != 1 {
		t.Fatal("verified pending object lost", objects)
	}
	if _, e = os.Stat(n.journal); e != nil {
		t.Fatal("intent journal lost", e)
	}
	if e = os.Chmod(dir, 0750); e != nil {
		t.Fatal(e)
	}
	if e = RecoverNative(context.Background(), n.dir, n.machine, nil, c.log); e != nil {
		t.Fatal("pending receipt publication stranded object", e)
	}
	d := readNativeSession(t, c, n.id)
	nr, _ := f.Get[uint64](d.Identity, 15)
	if nr.Value != 1 {
		t.Fatal(nr)
	}
}
