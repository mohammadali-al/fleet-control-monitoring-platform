package evidenceformat

import (
	"bytes"
	"context"
	"crypto/sha256"
	"hash"
	"io"
)

const (
	WorkerManifest  = uint64(1)
	ArchiveManifest = uint64(2)
	SessionDocument = uint64(3)
)

var metaMagic = []byte{'F', 'M', 'E', 'T', 'A', 0, 13, 10}
var metaEnd = []byte{'F', 'M', 'E', 'N', 'D', 0, 0, 1}

// PageSource yields whole bounded pages, including unknown page/row fields.
// Page keys are 1 kind, 2 ordinal, 3 rows. Writers preserve values verbatim.
type PageSource func(context.Context) (Fields, error)
type documentState struct {
	kind, pages, rows, entries, digests, refs uint64
	identity                                  Fields
	firstEntries, firstDigests, firstRefs     *uint64
	entryOrdinal, memberOrdinal               uint64
	memberActive                              bool
}

func (s *documentState) page(p Fields) error {
	if e := schema(p, ids(3, 254)); e != nil {
		return e
	}
	if e := require(p, 1, 2, 3); e != nil {
		return e
	}
	kind, e := uintAt(p, 1)
	if e != nil {
		return e
	}
	ord, e := uintAt(p, 2)
	if e != nil || ord != s.pages {
		return Corrupt
	}
	rows, e := Get[[]Raw](p, 3)
	if e != nil || len(rows.Value) == 0 {
		return Corrupt
	}
	if s.pages == 0 {
		if kind != 1 || len(rows.Value) != 1 {
			return Corrupt
		}
	} else if kind == 1 {
		return Corrupt
	}
	for _, b := range rows.Value {
		if len(b) > MaxRow {
			return LimitExceeded
		}
		f, e := DecodeFields(b)
		if e != nil {
			return e
		}
		if e = validateDocumentRow(s.kind, kind, f); e != nil {
			return e
		}
		switch kind {
		case 1:
			s.identity = f.Clone()
		case 2:
			typ, _ := uintAt(f, 253)
			if typ == 0 {
				if s.firstEntries == nil {
					v := ord
					s.firstEntries = &v
				}
				s.entryOrdinal = s.entries
				s.entries++
				s.memberActive = true
				members, _ := Get[[]string](f, 20)
				s.memberOrdinal = uint64(len(members.Value))
			} else {
				entry, e := uintAt(f, 1)
				if e != nil {
					return e
				}
				start, e := uintAt(f, 2)
				if e != nil || !s.memberActive || entry != s.entryOrdinal || start != s.memberOrdinal {
					return Corrupt
				}
				members, _ := Get[[]string](f, 3)
				if len(members.Value) == 0 {
					return Corrupt
				}
				s.memberOrdinal += uint64(len(members.Value))
			}
		case 3:
			if s.firstDigests == nil {
				v := ord
				s.firstDigests = &v
			}
			n, _ := uintAt(f, 1)
			if n != s.digests {
				return Corrupt
			}
			s.digests++
		case 5:
			if s.firstRefs == nil {
				v := ord
				s.firstRefs = &v
			}
			s.refs++
		}
		s.rows++
	}
	s.pages++
	return nil
}
func checkList(f Fields, k uint32, count uint64, first *uint64) error {
	v, e := Get[Fields](f, k)
	if e != nil {
		return e
	}
	if !v.Present || v.Null {
		if count != 0 {
			return Corrupt
		}
		return nil
	}
	n, e := uintAt(v.Value, 1)
	if e != nil || n != count {
		return Corrupt
	}
	if n != 0 {
		p, e := uintAt(v.Value, 2)
		if e != nil || first == nil || p != *first {
			return Corrupt
		}
	}
	return nil
}
func (s *documentState) finish() error {
	if s.identity == nil {
		return Corrupt
	}
	if s.kind == 3 {
		return checkList(s.identity, 17, s.digests, s.firstDigests)
	}
	if e := checkList(s.identity, 8, s.entries, s.firstEntries); e != nil {
		return e
	}
	return checkList(s.identity, 9, s.refs, s.firstRefs)
}
func documentHeader(kind uint64) []byte {
	b := make([]byte, 64)
	copy(b, metaMagic)
	le.PutUint16(b[8:], 1)
	le.PutUint16(b[12:], uint16(kind))
	le.PutUint16(b[14:], 1)
	d := sha256.Sum256(b[:32])
	copy(b[32:], d[:])
	return b
}
func parseDocumentHeader(b []byte) (uint64, error) {
	if len(b) != 64 || !bytes.Equal(b[:8], metaMagic) {
		return 0, Corrupt
	}
	if le.Uint16(b[8:]) != 1 {
		return 0, UnsupportedVersion
	}
	if le.Uint16(b[14:]) != 1 {
		return 0, UnsupportedCodec
	}
	if le.Uint64(b[16:]) != 0 || le.Uint64(b[24:]) != 0 {
		return 0, UnsupportedFeature
	}
	d := sha256.Sum256(b[:32])
	if !bytes.Equal(b[32:], d[:]) {
		return 0, Corrupt
	}
	kind := uint64(le.Uint16(b[12:]))
	if kind < 1 || kind > 3 {
		return 0, UnsupportedFeature
	}
	return kind, nil
}
func WriteManifest(ctx context.Context, w io.Writer, kind uint64, source PageSource, limits Limits) (Finalized, error) {
	if kind != WorkerManifest && kind != ArchiveManifest {
		return Finalized{}, UnsupportedFeature
	}
	return writeDocument(ctx, w, kind, source, limits)
}
func WriteSession(ctx context.Context, w io.Writer, source PageSource, limits Limits) (Finalized, error) {
	return writeDocument(ctx, w, SessionDocument, source, limits)
}
func writeDocument(ctx context.Context, w io.Writer, kind uint64, source PageSource, limits Limits) (result Finalized, err error) {
	l, e := limits.normalized()
	if e != nil {
		return result, e
	}
	if ctx == nil || w == nil || source == nil {
		return result, Corrupt
	}
	state := documentState{kind: kind}
	all := sha256.New()
	prefix := sha256.New()
	var size uint64
	write := func(b []byte, pre bool) error {
		n, e := add(size, uint64(len(b)))
		if e != nil || n > l.FileBytes || n > l.WorkBytes {
			return LimitExceeded
		}
		if e = writeFull(w, b); e != nil {
			return e
		}
		size = n
		all.Write(b)
		if pre {
			prefix.Write(b)
		}
		return nil
	}
	if e = write(documentHeader(kind), true); e != nil {
		return result, e
	}
	for {
		if e = check(ctx); e != nil {
			return result, e
		}
		p, e := source(ctx)
		if e == io.EOF {
			break
		}
		if e != nil {
			return result, e
		}
		b, e := EncodeFields(p)
		if e != nil {
			return result, e
		}
		if e = state.page(p); e != nil {
			return result, e
		}
		if state.rows > l.Rows {
			return result, LimitExceeded
		}
		var h [4]byte
		le.PutUint32(h[:], uint32(len(b)))
		if e = write(h[:], true); e != nil {
			return result, e
		}
		if e = write(b, true); e != nil {
			return result, e
		}
	}
	if e = state.finish(); e != nil {
		return result, e
	}
	foot := make([]byte, 64)
	copy(foot, metaEnd)
	le.PutUint64(foot[8:], size+64)
	le.PutUint64(foot[16:], state.pages)
	copy(foot[32:], prefix.Sum(nil))
	if e = write(foot, false); e != nil {
		return result, e
	}
	result.Bytes = size
	copy(result.SHA256[:], all.Sum(nil))
	return result, nil
}

type DocumentReader struct {
	ctx         context.Context
	r           io.Reader
	limits      Limits
	Kind        uint64
	state       documentState
	size        uint64
	prefix, all hash.Hash
	done        bool
	err         error
	Digest      Digest
}

func ReadManifest(ctx context.Context, r io.Reader, limits Limits) (*DocumentReader, error) {
	d, e := readDocument(ctx, r, limits)
	if e == nil && d.Kind == SessionDocument {
		return nil, UnsupportedFeature
	}
	return d, e
}
func ReadSession(ctx context.Context, r io.Reader, limits Limits) (*DocumentReader, error) {
	d, e := readDocument(ctx, r, limits)
	if e == nil && d.Kind != SessionDocument {
		return nil, UnsupportedFeature
	}
	return d, e
}
func readDocument(ctx context.Context, r io.Reader, limits Limits) (*DocumentReader, error) {
	l, e := limits.normalized()
	if e != nil {
		return nil, e
	}
	if ctx == nil || r == nil {
		return nil, Corrupt
	}
	d := &DocumentReader{ctx: ctx, r: r, limits: l, prefix: sha256.New(), all: sha256.New()}
	b := make([]byte, 64)
	if e = d.read(b, true); e != nil {
		return nil, e
	}
	d.Kind, e = parseDocumentHeader(b)
	if e != nil {
		return nil, e
	}
	d.state.kind = d.Kind
	return d, nil
}
func (d *DocumentReader) read(b []byte, pre bool) error {
	if e := check(d.ctx); e != nil {
		return e
	}
	size, e := add(d.size, uint64(len(b)))
	if e != nil || size > d.limits.FileBytes || size > d.limits.WorkBytes {
		return LimitExceeded
	}
	if e = readFull(d.r, b); e != nil {
		return e
	}
	d.size = size
	d.all.Write(b)
	if pre {
		d.prefix.Write(b)
	}
	return nil
}
func (d *DocumentReader) NextPage() (page Fields, err error) {
	if d.err != nil {
		return nil, d.err
	}
	if d.done {
		return nil, io.EOF
	}
	defer func() {
		if err != nil && err != io.EOF {
			d.err = err
		}
	}()
	head := make([]byte, 4)
	if e := d.read(head, false); e != nil {
		return nil, e
	}
	if bytes.Equal(head, metaEnd[:4]) {
		foot := make([]byte, 64)
		copy(foot, head)
		if e := d.read(foot[4:], false); e != nil {
			return nil, e
		}
		if !bytes.Equal(foot[:8], metaEnd) || le.Uint64(foot[8:]) != d.size || le.Uint64(foot[16:]) != d.state.pages || le.Uint64(foot[24:]) != 0 || !bytes.Equal(foot[32:], d.prefix.Sum(nil)) {
			return nil, Corrupt
		}
		if e := d.state.finish(); e != nil {
			return nil, e
		}
		var x [1]byte
		n, e := d.r.Read(x[:])
		if n != 0 || e != io.EOF {
			return nil, Corrupt
		}
		d.done = true
		copy(d.Digest[:], d.all.Sum(nil))
		return nil, io.EOF
	}
	n := uint64(le.Uint32(head))
	if n == 0 || n > MaxPage {
		return nil, LimitExceeded
	}
	d.prefix.Write(head)
	body := make([]byte, int(n))
	if e := d.read(body, true); e != nil {
		return nil, e
	}
	p, e := DecodeFields(body)
	if e != nil {
		return nil, e
	}
	if e = d.state.page(p); e != nil {
		return nil, e
	}
	if d.state.rows > d.limits.Rows {
		return nil, LimitExceeded
	}
	return p, nil
}
func (d *DocumentReader) Finish() error {
	for {
		_, e := d.NextPage()
		if e == io.EOF {
			return nil
		}
		if e != nil {
			return e
		}
	}
}
