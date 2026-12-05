package evidenceformat

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
)

type streamDescriptor struct {
	kind, offset, pages, rows, bytes uint64
	digest                           Digest
}
type MetadataReader struct {
	ctx      context.Context
	r        io.ReaderAt
	size     uint64
	limits   Limits
	Header   Header
	Root     Fields
	foot     footer
	streams  []streamDescriptor
	RootPage Fields
	scratch  ScratchFactory
}

// metaRange is the only ReaderAt retained by MetadataReader. Packet ranges are denied.
type metaRange struct {
	r                io.ReaderAt
	start, end, size uint64
}

func (r metaRange) ReadAt(b []byte, off int64) (int, error) {
	if off < 0 {
		return 0, Corrupt
	}
	a := uint64(off)
	z, e := add(a, uint64(len(b)))
	if e != nil || z > r.size || !(z <= HeaderSize || a >= r.start && z <= r.end || a >= r.size-FooterSize) {
		return 0, fmt.Errorf("%w: metadata attempted packet access", Corrupt)
	}
	return r.r.ReadAt(b, off)
}
func at(r io.ReaderAt, b []byte, off uint64) error {
	n, e := r.ReadAt(b, int64(off))
	if n != len(b) {
		return Truncated
	}
	if e != nil && e != io.EOF {
		return e
	}
	return nil
}
func readIndexPage(r io.ReaderAt, off, end uint64) (frame, Fields, uint64, []byte, error) {
	var zero frame
	if off > end || end-off < FrameSize {
		return zero, nil, 0, nil, Truncated
	}
	head := make([]byte, FrameSize)
	if e := at(r, head, off); e != nil {
		return zero, nil, 0, nil, e
	}
	f, e := parseFrame(head)
	if e != nil {
		return f, nil, 0, nil, e
	}
	if f.typ != 2 || f.c > end-off-FrameSize {
		return f, nil, 0, nil, Corrupt
	}
	body := make([]byte, int(f.c))
	if e = at(r, body, off+FrameSize); e != nil {
		return f, nil, 0, nil, e
	}
	sum := sha256.Sum256(body)
	if sum != f.digest {
		return f, nil, 0, nil, Corrupt
	}
	p, e := DecodeFields(body)
	if e != nil {
		return f, nil, 0, nil, e
	}
	if e = schema(p, ids(6, 254)); e != nil {
		return f, nil, 0, nil, e
	}
	if e = require(p, 1, 2, 3, 4, 5); e != nil {
		return f, nil, 0, nil, e
	}
	major, e := uintAt(p, 2)
	if e != nil || major != 1 {
		return f, nil, 0, nil, UnsupportedVersion
	}
	if _, e = uintAt(p, 3); e != nil {
		return f, nil, 0, nil, e
	}
	rows, e := Get[[]Raw](p, 5)
	if e != nil || uint32(len(rows.Value)) != f.count {
		return f, nil, 0, nil, Corrupt
	}
	if _, e = uintAt(p, 4); e != nil {
		return f, nil, 0, nil, e
	}
	link, e := Get[uint64](p, 6)
	if e != nil || !link.Present {
		return f, nil, 0, nil, Corrupt
	}
	ord, _ := uintAt(p, 4)
	if !link.Null && link.Value != ord+1 {
		return f, nil, 0, nil, Corrupt
	}
	raw := append(head, body...)
	return f, p, off + FrameSize + f.c, raw, nil
}
func OpenMetadata(ctx context.Context, r io.ReaderAt, size int64, limits Limits, scratch ScratchFactory) (*MetadataReader, error) {
	l, e := limits.normalized()
	if e != nil {
		return nil, e
	}
	if ctx == nil || r == nil || scratch == nil || size < HeaderSize+FooterSize {
		return nil, Unfinalized
	}
	if uint64(size) > l.FileBytes {
		return nil, LimitExceeded
	}
	h := make([]byte, HeaderSize)
	if e = at(r, h, 0); e != nil {
		return nil, e
	}
	header, e := parseHeader(h)
	if e != nil {
		return nil, e
	}
	b := make([]byte, FooterSize)
	if e = at(r, b, uint64(size-FooterSize)); e != nil {
		return nil, e
	}
	foot, e := parseFooter(b, uint64(size))
	if e != nil {
		return nil, e
	}
	if foot.length > l.IndexBytes || foot.length > l.WorkBytes {
		return nil, LimitExceeded
	}
	m := &MetadataReader{ctx: ctx, r: metaRange{r, foot.start, uint64(size - FooterSize), uint64(size)}, size: uint64(size), limits: l, Header: header, foot: foot, scratch: scratch}
	if e = m.validate(); e != nil {
		return nil, e
	}
	return m, nil
}
func (m *MetadataReader) validate() error {
	budget := diskBudget{max: m.limits.ScratchBytes}
	reconcile := newSort(m.ctx, m.scratch, &budget, m.limits.SortMemory)
	defer reconcile.close()
	var sessionMissing, sessionStored, sessionFull uint64
	sessionFullKnown := true
	off := m.foot.start
	end := off + m.foot.length
	index := sha256.New()
	streamHash := sha256.New()
	var pages, rows, kind, start, streamPages, streamRows, streamBytes uint64
	var computed []streamDescriptor
	var prevLinkNull = true
	var packetEnd uint64 = HeaderSize
	var packetOrdinal, recordEnd, sessionRecords, flowRecords, binRecords, sessionFirst uint64
	var haveSession bool
	finishStream := func() {
		if kind != 0 && kind != 6 {
			var d Digest
			copy(d[:], streamHash.Sum(nil))
			computed = append(computed, streamDescriptor{kind, start, streamPages, streamRows, streamBytes, d})
		}
		streamHash.Reset()
		streamPages = 0
		streamRows = 0
		streamBytes = 0
	}
	for off < end {
		if e := check(m.ctx); e != nil {
			return e
		}
		f, p, next, raw, e := readIndexPage(m.r, off, end)
		if e != nil {
			return e
		}
		k, e := uintAt(p, 1)
		if e != nil {
			return e
		}
		ord, _ := uintAt(p, 4)
		if ord != pages || f.ordinal != m.foot.frames+pages {
			return Corrupt
		}
		if k < 1 || k > 6 || k < kind {
			return UnsupportedFeature
		}
		if k != kind {
			if !prevLinkNull {
				return Corrupt
			}
			finishStream()
			kind = k
			start = off
		} else if prevLinkNull {
			return Corrupt
		}
		streamHash.Write(raw)
		streamBytes += uint64(len(raw))
		streamPages++
		index.Write(raw)
		pageRows, _ := Get[[]Raw](p, 5)
		if len(pageRows.Value) == 0 {
			return Corrupt
		}
		streamRows += uint64(len(pageRows.Value))
		for _, b := range pageRows.Value {
			if len(b) > MaxRow {
				return LimitExceeded
			}
			row, e := DecodeFields(b)
			if e != nil {
				return e
			}
			if e = validateIndexRow(k, row); e != nil {
				return e
			}
			rows++
			if rows > m.limits.Rows {
				return LimitExceeded
			}
			switch k {
			case 1:
				ordinal, _ := uintAt(row, 1)
				a, _ := uintAt(row, 2)
				n, _ := uintAt(row, 3)
				first, _ := uintAt(row, 4)
				count, _ := uintAt(row, 5)
				u, _ := uintAt(row, 6)
				c, _ := uintAt(row, 7)
				if ordinal != packetOrdinal || a != packetEnd || first != recordEnd || count == 0 || count > MaxRecords || u > MaxDecoded || c > MaxStored || n != FrameSize+c {
					return Corrupt
				}
				packetEnd, e = add(packetEnd, n)
				if e != nil || packetEnd > m.foot.start {
					return Corrupt
				}
				recordEnd, e = add(recordEnd, count)
				if e != nil {
					return e
				}
				packetOrdinal++
			case 2:
				bucket, e := sessionBucket(Fields{1: row[1]})
				if e != nil {
					return e
				}
				state, _ := uintAt(row, 2)
				if state == 1 {
					bucket, e = sessionBucket(Fields{})
					if e != nil {
						return e
					}
				}
				n, _ := uintAt(row, 3)
				missing, _ := uintAt(row, 14)
				if missing > n {
					return Corrupt
				}
				event, _ := EncodeFields(fields(uint32(1), uint64(1), uint32(2), n, uint32(3), missing))
				if e = reconcile.put(bucket, event); e != nil {
					return e
				}
				sessionMissing, e = add(sessionMissing, missing)
				if e != nil {
					return e
				}
				stored, _ := uintAt(row, 4)
				sessionStored, e = add(sessionStored, stored)
				if e != nil {
					return e
				}
				full, _ := Get[uint64](row, 5)
				if !full.Present || full.Null {
					sessionFullKnown = false
				} else {
					sessionFull, e = add(sessionFull, full.Value)
					if e != nil {
						return e
					}
				}
				n, _ = uintAt(row, 3)
				sessionRecords, e = add(sessionRecords, n)
				if e != nil {
					return e
				}
				first, _ := uintAt(row, 13)
				if haveSession && first <= sessionFirst {
					return Corrupt
				}
				sessionFirst = first
				haveSession = true
			case 3:
				n, _ := uintAt(row, 5)
				flowRecords, e = add(flowRecords, n)
				if e != nil {
					return e
				}
			case 4:
				n, _ := uintAt(row, 3)
				event, _ := EncodeFields(fields(uint32(1), uint64(2), uint32(2), n))
				if e = reconcile.put(row[1], event); e != nil {
					return e
				}
				n, _ = uintAt(row, 3)
				binRecords, e = add(binRecords, n)
				if e != nil {
					return e
				}
			case 6:
				if len(pageRows.Value) != 1 || next != end || !null(p, 6) || f.digest != m.foot.root {
					return Corrupt
				}
				m.Root = row
				m.RootPage = p.Clone()
			}
		}
		prevLinkNull = null(p, 6)
		pages++
		off = next
	}
	if !prevLinkNull || m.Root == nil || pages != m.foot.pages {
		return Corrupt
	}
	finishStream()
	if len(computed) > 5 {
		return Corrupt
	}
	descs, e := Get[[]Fields](m.Root, 13)
	if e != nil || len(descs.Value) != len(computed) {
		return Corrupt
	}
	for i, d := range computed {
		f := descs.Value[i]
		if e = schema(f, ids(6)); e != nil {
			return e
		}
		for k, v := range map[uint32]uint64{1: d.kind, 2: d.offset, 3: d.pages, 4: d.rows, 5: d.bytes} {
			actual, e := uintAt(f, k)
			if e != nil || v != actual {
				return Corrupt
			}
		}
		hash, e := Get[[]byte](f, 6)
		if e != nil || !bytes.Equal(hash.Value, d.digest[:]) {
			return Corrupt
		}
	}
	m.streams = computed
	rootID, e := Get[[]byte](m.Root, 1)
	if e != nil || !bytes.Equal(rootID.Value, m.Header.LogicalID[:]) {
		return Corrupt
	}
	n, _ := uintAt(m.Root, 3)
	missing, _ := uintAt(m.Root, 20)
	bins, e := add(binRecords, missing)
	if e != nil {
		return e
	}
	exact, _ := Get[bool](m.Root, 16)
	physical, _ := uintAt(m.Root, 18)
	stored, _ := uintAt(m.Root, 4)
	full, _ := Get[uint64](m.Root, 5)
	if sessionMissing != missing || stored != sessionStored || full.Present && !full.Null && (!sessionFullKnown || full.Value != sessionFull) {
		return Corrupt
	}
	if e = checkSessionBins(reconcile); e != nil {
		return e
	}
	if n != m.foot.records || recordEnd != n || sessionRecords != n || packetEnd != m.foot.start || physical != packetEnd-HeaderSize || bins != n || exact.Value && flowRecords != n || flowRecords > n {
		return Corrupt
	}
	dirPagesRows := uint64(0)
	for _, d := range computed {
		if d.kind == 1 {
			dirPagesRows = d.rows
		}
	}
	if dirPagesRows != m.foot.frames {
		return Corrupt
	}
	if !bytes.Equal(index.Sum(nil), m.foot.index[:]) {
		return Corrupt
	}
	return nil
}

type IndexIterator struct {
	m                     *MetadataReader
	ctx                   context.Context
	stream                streamDescriptor
	off, page, rows, work uint64
	pending               []Raw
	index                 int
	Page                  Fields
}

func (m *MetadataReader) Iterate(ctx context.Context, kind uint64) (*IndexIterator, error) {
	if ctx == nil {
		return nil, Corrupt
	}
	it := &IndexIterator{m: m, ctx: ctx}
	if kind == 6 {
		it.stream = streamDescriptor{kind: 6}
		it.Page = m.RootPage.Clone()
		it.pending = []Raw{}
		b, e := EncodeFields(m.Root)
		if e != nil {
			return nil, e
		}
		it.pending = append(it.pending, b)
		return it, nil
	}
	for _, d := range m.streams {
		if d.kind == kind {
			it.stream = d
			it.off = d.offset
			return it, nil
		}
	}
	if kind < 1 || kind > 6 {
		return nil, UnsupportedFeature
	}
	return it, nil
}
func (it *IndexIterator) Next() (Fields, error) {
	if e := check(it.ctx); e != nil {
		return nil, e
	}
	if it.index < len(it.pending) {
		b := it.pending[it.index]
		it.index++
		it.rows++
		if it.rows > it.m.limits.Rows {
			return nil, LimitExceeded
		}
		return DecodeFields(b)
	}
	if it.page >= it.stream.pages {
		return nil, io.EOF
	}
	_, p, next, raw, e := readIndexPage(it.m.r, it.off, it.m.foot.start+it.m.foot.length)
	if e != nil {
		return nil, e
	}
	it.work += uint64(len(raw))
	if it.work > it.m.limits.WorkBytes {
		return nil, LimitExceeded
	}
	it.Page = p
	v, e := Get[[]Raw](p, 5)
	if e != nil {
		return nil, e
	}
	it.pending = v.Value
	it.index = 0
	it.off = next
	it.page++
	return it.Next()
}

func checkSessionBins(s *externalSort) error {
	r, e := s.finish()
	if e != nil {
		return e
	}
	defer r.close()
	var key []byte
	var records, missing, bins uint64
	haveSession := false
	flush := func() error {
		if key != nil && (!haveSession || missing > records || records-missing != bins) {
			return Corrupt
		}
		return nil
	}
	for {
		if e = check(s.ctx); e != nil {
			return e
		}
		x, e := readItem(r.s)
		if e == io.EOF {
			break
		}
		if e != nil {
			return e
		}
		if !bytes.Equal(key, x.k) {
			if e = flush(); e != nil {
				return e
			}
			key = x.k
			records = 0
			missing = 0
			bins = 0
			haveSession = false
		}
		f, e := DecodeFields(x.v)
		if e != nil {
			return e
		}
		kind, _ := uintAt(f, 1)
		n, _ := uintAt(f, 2)
		if kind == 1 {
			if haveSession {
				return Corrupt
			}
			haveSession = true
			records = n
			missing, _ = uintAt(f, 3)
		} else {
			bins, e = add(bins, n)
			if e != nil {
				return e
			}
		}
	}
	return flush()
}
