// Package evidencestore owns opaque evidence publication. It deliberately has no
// dependency on capture, channel, packet decoding, or the server archive.
package evidencestore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	f "github.com/mohammadali-al/fleet-control-monitoring-platform/internal/evidenceformat"
)

const ManifestName = "manifest.cbor"
const MaxObjects = 1024
const MaxDocument = 16 << 20
const MaxPages = 1024
const NativeSessionState = uint32(1024)

var ErrConflict = errors.New("evidence store: immutable identity conflict")
var ErrDependencies = errors.New("evidence store: referenced objects unavailable")
var ErrLimit = errors.New("evidence store: explicit operation limit exceeded")

type Object struct {
	Kind       uint16 `json:"kind"`
	Format     uint16 `json:"format,omitempty"`
	ID         string `json:"id"`
	SHA256     string `json:"sha256"`
	Bytes      uint64 `json:"bytes"`
	File       string `json:"file"`
	Session    string `json:"session,omitempty"`
	Generation uint64 `json:"generation,omitempty"`
	Versioned  bool   `json:"versioned,omitempty"`
	Final      bool   `json:"final,omitempty"`
}

func (o Object) Key() string { return fmt.Sprintf("%d:%s:%s", o.Kind, o.ID, o.SHA256) }
func (o Object) Validate() error {
	if o.Kind < 1 || o.Kind > 3 || o.Bytes == 0 || o.Bytes > f.MaxFile || o.Kind != 1 && o.Bytes > MaxDocument || !Safe(o.File) || len(o.Session) > 4096 {
		return f.Corrupt
	}
	if _, e := f.ParseDigest(o.ID); e != nil {
		return e
	}
	if _, e := f.ParseDigest(o.SHA256); e != nil {
		return e
	}
	return nil
}
func Safe(s string) bool {
	return s != "" && s != "." && s != ".." && len(s) <= 255 && !strings.ContainsAny(s, "/\\\x00\n\r")
}
func Hex(d f.Digest) string { return hex.EncodeToString(d[:]) }
func field[T any](p f.Fields, k uint32) (T, error) {
	v, e := f.Get[T](p, k)
	if e == nil && (!v.Present || v.Null) {
		e = f.Corrupt
	}
	return v.Value, e
}
func digest(p f.Fields, k uint32) (string, error) {
	b, e := field[[]byte](p, k)
	if e != nil || len(b) != 32 {
		return "", f.Corrupt
	}
	return hex.EncodeToString(b), nil
}

type Document struct {
	Kind     uint64
	Pages    []f.Fields
	Identity f.Fields
	Digest   f.Digest
	Bytes    uint64
}

// ReadDocument has explicit memory/work limits and consumes validated EOF. No
// digest or row escapes a successful return before footer validation.
func ReadDocument(ctx context.Context, r io.Reader, session bool) (*Document, error) {
	var d *f.DocumentReader
	var e error
	l := f.Limits{FileBytes: MaxDocument, WorkBytes: MaxDocument, Rows: MaxObjects * 16}
	if session {
		d, e = f.ReadSession(ctx, r, l)
	} else {
		d, e = f.ReadManifest(ctx, r, l)
	}
	if e != nil {
		return nil, e
	}
	out := &Document{Kind: d.Kind}
	for {
		p, e := d.NextPage()
		if e == io.EOF {
			break
		}
		if e != nil {
			return nil, e
		}
		if len(out.Pages) >= MaxPages {
			return nil, ErrLimit
		}
		out.Pages = append(out.Pages, p)
		if len(out.Pages) == 1 {
			rows, e := field[[]f.Fields](p, 3)
			if e != nil || len(rows) != 1 {
				return nil, f.Corrupt
			}
			out.Identity = rows[0]
		}
	}
	if e = d.Finish(); e != nil {
		return nil, e
	}
	out.Digest = d.Digest
	return out, nil
}
func ReadFile(ctx context.Context, p string, session bool) (*Document, error) {
	h, e := OpenRegular(p)
	if e != nil {
		return nil, e
	}
	defer h.Close()
	st, e := h.Stat()
	if e != nil {
		return nil, e
	}
	if st.Size() > MaxDocument {
		return nil, ErrLimit
	}
	d, e := ReadDocument(ctx, h, session)
	if e == nil {
		d.Bytes = uint64(st.Size())
	}
	return d, e
}
func (d *Document) Rows(kind uint64, fn func(f.Fields) error) error {
	for _, p := range d.Pages {
		k, e := field[uint64](p, 1)
		if e != nil {
			return e
		}
		if k != kind {
			continue
		}
		rows, e := field[[]f.Fields](p, 3)
		if e != nil {
			return e
		}
		for _, r := range rows {
			if e = fn(r); e != nil {
				return e
			}
		}
	}
	return nil
}
func (d *Document) Write(ctx context.Context, w io.Writer) (f.Finalized, error) {
	i := 0
	src := func(context.Context) (f.Fields, error) {
		if i == len(d.Pages) {
			return nil, io.EOF
		}
		p := d.Pages[i]
		i++
		return p, nil
	}
	if d.Kind == f.SessionDocument {
		return f.WriteSession(ctx, w, src, f.Limits{FileBytes: MaxDocument, WorkBytes: MaxDocument})
	}
	return f.WriteManifest(ctx, w, d.Kind, src, f.Limits{FileBytes: MaxDocument, WorkBytes: MaxDocument})
}
func page(kind, ordinal uint64, rows []f.Fields) (f.Fields, error) {
	return f.NewFields(map[uint32]any{1: kind, 2: ordinal, 3: rows})
}
func (d *Document) Bind(machine string) error {
	if !Safe(machine) {
		return f.Corrupt
	}
	if d.Kind == f.SessionDocument {
		id, e := field[string](d.Identity, 2)
		if e != nil || id == "" || len(id) > 4096 {
			return f.Corrupt
		}
		got, e := digest(d.Identity, 23)
		if e != nil || got != Hex(f.SessionID(f.MachineID(machine), id)) {
			return f.Corrupt
		}
		return nil
	}
	name, e := field[string](d.Identity, 3)
	if e != nil || name != machine {
		return f.Corrupt
	}
	got, e := digest(d.Identity, 5)
	if e != nil || got != Hex(f.MachineID(machine)) {
		return f.Corrupt
	}
	return nil
}
func SessionObject(d *Document) (Object, error) {
	id, e := field[string](d.Identity, 2)
	if e != nil {
		return Object{}, e
	}
	logical, e := digest(d.Identity, 23)
	if e != nil {
		return Object{}, e
	}
	o := Object{Kind: 2, ID: logical, SHA256: Hex(d.Digest), Bytes: d.Bytes, File: f.SessionFilename(id), Session: id}
	if gen, e := field[uint64](d.Identity, 24); e == nil {
		o.Generation = gen
	}
	if raw, ok := d.Identity[NativeSessionState]; ok {
		s, e := f.DecodeFields(raw)
		if e != nil || len(s) != 2 {
			return o, f.Corrupt
		}
		gen, e := field[uint64](s, 1)
		if e != nil {
			return o, e
		}
		final, e := field[bool](s, 2)
		if e != nil {
			return o, e
		}
		base, e := field[uint64](d.Identity, 24)
		if e != nil || base != gen {
			return o, f.Corrupt
		}
		o.Generation = gen
		o.Final = final
		o.Versioned = true
	}
	return o, o.Validate()
}
func EntryObject(r f.Fields) (Object, error) {
	id, e := digest(r, 12)
	if e != nil {
		return Object{}, e
	}
	sum, e := digest(r, 3)
	if e != nil {
		return Object{}, e
	}
	n, e := field[uint64](r, 4)
	if e != nil {
		return Object{}, e
	}
	name, e := field[string](r, 2)
	if e != nil {
		return Object{}, e
	}
	format, e := field[uint64](r, 13)
	if e != nil || (format != 1 && format != 2) {
		return Object{}, f.UnsupportedFeature
	}
	o := Object{Kind: 1, Format: uint16(format), ID: id, SHA256: sum, Bytes: n, File: name}
	return o, o.Validate()
}
func OpenRegular(p string) (*os.File, error) {
	if e := NoSymlinks(p); e != nil {
		return nil, e
	}
	h, e := os.Open(p)
	if e != nil {
		return nil, e
	}
	st, e := h.Stat()
	if e != nil || !st.Mode().IsRegular() {
		h.Close()
		return nil, f.Corrupt
	}
	return h, nil
}

// NoSymlinks rejects the leaf. Store paths additionally use Confined to reject
// every untrusted descendant; trusted configured ancestors are canonicalized.
func NoSymlinks(p string) error {
	st, e := os.Lstat(p)
	if e != nil && os.IsNotExist(e) {
		return nil
	}
	if e != nil {
		return e
	}
	if st.Mode()&os.ModeSymlink != 0 {
		return f.Corrupt
	}
	return nil
}
func Confined(root, rel string) (string, error) {
	if filepath.IsAbs(rel) || rel == "" {
		return "", f.Corrupt
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	p := root
	for _, part := range parts {
		if !Safe(part) {
			return "", f.Corrupt
		}
		p = filepath.Join(p, part)
		if e := NoSymlinks(p); e != nil {
			return "", e
		}
	}
	return p, nil
}
func SyncDir(p string) error {
	h, e := os.Open(p)
	if e != nil {
		return e
	}
	defer h.Close()
	return h.Sync()
}
func Atomic(ctx context.Context, p string, write func(io.Writer) error) error {
	if e := NoSymlinks(p); e != nil {
		return e
	}
	dir := filepath.Dir(p)
	if e := os.MkdirAll(dir, 0750); e != nil {
		return e
	}
	h, e := os.CreateTemp(dir, ".evidence-*.tmp")
	if e != nil {
		return e
	}
	defer os.Remove(h.Name())
	defer h.Close()
	if e = write(h); e != nil {
		return e
	}
	if e = ctx.Err(); e != nil {
		return e
	}
	if e = h.Chmod(0640); e != nil {
		return e
	}
	if e = h.Sync(); e != nil {
		return e
	}
	if e = h.Close(); e != nil {
		return e
	}
	if e = os.Rename(h.Name(), p); e != nil {
		return e
	}
	return SyncDir(dir)
}
func Hash(ctx context.Context, h *os.File, n uint64) (string, error) {
	if n > f.MaxFile {
		return "", ErrLimit
	}
	if _, e := h.Seek(0, 0); e != nil {
		return "", e
	}
	sum := sha256.New()
	buf := make([]byte, 64<<10)
	var total uint64
	for {
		if e := ctx.Err(); e != nil {
			return "", e
		}
		k, e := h.Read(buf)
		total += uint64(k)
		if total > n {
			return "", f.Corrupt
		}
		sum.Write(buf[:k])
		if e == io.EOF {
			break
		}
		if e != nil {
			return "", e
		}
		if k == 0 {
			return "", io.ErrNoProgress
		}
	}
	if total != n {
		return "", f.Corrupt
	}
	return hex.EncodeToString(sum.Sum(nil)), nil
}
