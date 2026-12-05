package capture

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"

	f "github.com/mohammadali-al/fleet-control-monitoring-platform/internal/evidenceformat"
	st "github.com/mohammadali-al/fleet-control-monitoring-platform/internal/evidencestore"
)

const activationName = ".native-activation.cbor"

func activation(machine string) ([]byte, error) {
	x, e := f.NewFields(map[uint32]any{1: machine, 2: []uint64{1, 1, 1, 1, 1, 1}})
	if e != nil {
		return nil, e
	}
	return f.EncodeFields(x)
}

// NativeActivated recognizes only our durable capability proof, never existing FEV files.
func NativeActivated(dir, machine string) (bool, error) {
	want, e := activation(machine)
	if e != nil {
		return false, e
	}
	h, e := st.OpenRegular(filepath.Join(dir, activationName))
	if os.IsNotExist(e) {
		return false, nil
	}
	if e != nil {
		return false, e
	}
	defer h.Close()
	b, e := io.ReadAll(io.LimitReader(h, 4097))
	if e != nil {
		return false, e
	}
	if len(b) > 4096 {
		return false, f.LimitExceeded
	}
	if !bytes.Equal(b, want) {
		return false, fmt.Errorf("capture: native activation proof identity/codec mismatch")
	}
	return true, nil
}
func ActivateNative(ctx context.Context, dir, machine string) error {
	if !st.Safe(machine) {
		return f.Corrupt
	}
	if e := os.MkdirAll(dir, 0750); e != nil {
		return e
	}
	b, e := activation(machine)
	if e != nil {
		return e
	}
	return st.Atomic(ctx, filepath.Join(dir, activationName), func(w io.Writer) error { _, e := w.Write(b); return e })
}
