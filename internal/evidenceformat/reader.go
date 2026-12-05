package evidenceformat

import (
	"bytes"
	"context"
	"crypto/sha256"
	"hash"
	"io"
)

type PacketReader struct {
	ctx                   context.Context
	r                     io.Reader
	limits                Limits
	factory               ScratchFactory
	Header                Header
	header                []byte
	size, frames, records uint64
	prefix, physical      hash.Hash
	body                  []byte
	cursor                int
	contexts              []Fields
	remaining             uint32
	pending               []byte
	finished, ended       bool
	err                   error
	metadata              *MetadataReader
	observed              Scratch
	observedBytes         uint64
	current               frame
	currentOffset         uint64
	currentTally          tally
}

func NewPacketReader(ctx context.Context, r io.Reader, limits Limits, scratch ScratchFactory) (*PacketReader, error) {
	l, e := limits.normalized()
	if e != nil {
		return nil, e
	}
	if ctx == nil || r == nil || scratch == nil {
		return nil, Corrupt
	}
	p := &PacketReader{ctx: ctx, r: r, limits: l, factory: scratch, prefix: sha256.New(), physical: sha256.New()}
	p.header = make([]byte, HeaderSize)
	if e = p.read(p.header, true); e != nil {
		return nil, e
	}
	p.Header, e = parseHeader(p.header)
	if e != nil {
		return nil, e
	}
	return p, nil
}
func (p *PacketReader) read(b []byte, prefix bool) error {
	if e := check(p.ctx); e != nil {
		return e
	}
	n, e := add(p.size, uint64(len(b)))
	if e != nil || n > p.limits.FileBytes || n > p.limits.WorkBytes {
		return LimitExceeded
	}
	if e = readFull(p.r, b); e != nil {
		return e
	}
	p.size = n
	p.physical.Write(b)
	if prefix {
		p.prefix.Write(b)
	}
	return nil
}
func (p *PacketReader) Next() (record Record, err error) {
	if p.err != nil {
		return record, p.err
	}
	if p.ended {
		return record, io.EOF
	}
	defer func() {
		if err != nil && err != io.EOF {
			p.err = err
			_ = p.Close()
		}
	}()
	if e := check(p.ctx); e != nil {
		return record, e
	}
	if p.remaining == 0 {
		h := make([]byte, FrameSize)
		if e := p.read(h, false); e != nil {
			return record, e
		}
		if bytes.Equal(h[:8], endMagic) {
			return record, Corrupt
		}
		f, e := parseFrame(h)
		if e != nil {
			return record, e
		}
		if f.typ == 2 {
			p.pending = h
			p.ended = true
			return record, io.EOF
		}
		if f.ordinal != p.frames || f.first != p.records {
			return record, Corrupt
		}
		p.prefix.Write(h)
		body := make([]byte, int(f.c))
		if e = p.read(body, true); e != nil {
			return record, e
		}
		d := sha256.Sum256(body)
		if d != f.digest {
			return record, Corrupt
		}
		decoded, e := decodeBlock(body, f.u)
		if e != nil {
			return record, e
		}
		if len(decoded) < 4 {
			return record, Corrupt
		}
		n := uint64(le.Uint32(decoded))
		if n > MaxContextBytes || n > uint64(len(decoded)-4) {
			return record, LimitExceeded
		}
		if e = preflight(decoded[4:4+int(n)], MaxContextBytes); e != nil {
			return record, e
		}
		var contexts []Fields
		if e = dec.Unmarshal(decoded[4:4+int(n)], &contexts); e != nil || len(contexts) == 0 || len(contexts) > MaxContexts {
			return record, Corrupt
		}
		for _, c := range contexts {
			known := map[uint32]bool{0: true, 1: true, 15: true, 16: true, 17: true, 18: true}
			if e = schema(c, known); e != nil {
				return record, e
			}
			if e = types(c, []uint32{1, 15, 16, 17}, nil, []uint32{18}, nil, nil); e != nil {
				return record, e
			}
		}
		p.current = f
		p.currentOffset = p.size - FrameSize - f.c
		p.currentTally = newTally()
		p.contexts = contexts
		p.body = decoded
		p.cursor = 4 + int(n)
		p.remaining = f.count
		p.frames++
	}
	record, e := decodePacketRecord(p.body, &p.cursor, p.contexts)
	if e != nil {
		return record, e
	}
	if e = p.currentTally.addRecord(record); e != nil {
		return record, e
	}
	p.remaining--
	p.records++
	if p.records > p.limits.Rows {
		return record, LimitExceeded
	}
	if p.remaining == 0 && p.cursor != len(p.body) {
		return record, Corrupt
	}
	if p.remaining == 0 {
		if e = p.observe(); e != nil {
			return record, e
		}
	}
	return record, nil
}

// Finish drains any unread records, validates the finalized index/footer and closes scratch.
// A successful return is the only complete-container verdict of a streaming read.
func (p *PacketReader) Finish() (result Finalized, err error) {
	if p.finished {
		return result, Unfinalized
	}
	if p.err != nil {
		return result, p.err
	}
	p.finished = true
	defer p.Close()
	defer func() {
		if err != nil {
			p.err = err
		}
	}()
	for !p.ended {
		_, e := p.Next()
		if e == io.EOF {
			break
		}
		if e != nil {
			return result, e
		}
	}
	scratch, e := p.factory()
	if e != nil {
		return result, e
	}
	defer scratch.Close()
	indexStart := p.size - FrameSize
	var indexBytes uint64
	h := p.pending
	for {
		f, e := parseFrame(h)
		if e != nil {
			return result, e
		}
		if f.typ != 2 {
			return result, Corrupt
		}
		if indexBytes+FrameSize+f.c > p.limits.IndexBytes || indexBytes+FrameSize+f.c+p.observedBytes > p.limits.ScratchBytes {
			return result, LimitExceeded
		}
		if e = writeFull(scratch, h); e != nil {
			return result, e
		}
		body := make([]byte, int(f.c))
		if e = p.read(body, false); e != nil {
			return result, e
		}
		if e = writeFull(scratch, body); e != nil {
			return result, e
		}
		indexBytes += FrameSize + f.c
		magic := make([]byte, 8)
		if e = p.read(magic, false); e != nil {
			return result, e
		}
		if bytes.Equal(magic, endMagic) {
			tail := make([]byte, FooterSize)
			copy(tail, magic)
			if e = p.read(tail[8:], false); e != nil {
				return result, e
			}
			foot, e := parseFooter(tail, p.size)
			if e != nil {
				return result, e
			}
			if foot.start != indexStart || foot.length != indexBytes || foot.frames != p.frames || foot.records != p.records || !bytes.Equal(foot.prefix[:], p.prefix.Sum(nil)) {
				return result, Corrupt
			}
			var extra [1]byte
			n, e := p.r.Read(extra[:])
			if n != 0 || e != io.EOF {
				if e == nil && n == 0 {
					return result, io.ErrNoProgress
				}
				return result, Corrupt
			}
			virtual := &spooledMetadata{header: p.header, footer: tail, index: scratch, start: indexStart, size: p.size}
			childLimits := p.limits
			childLimits.ScratchBytes -= indexBytes + p.observedBytes
			if childLimits.ScratchBytes == 0 {
				return result, LimitExceeded
			}
			meta, e := OpenMetadata(p.ctx, virtual, int64(p.size), childLimits, p.factory)
			if e != nil {
				return result, e
			}
			if e = p.compareObserved(meta); e != nil {
				return result, e
			}
			result = Finalized{Bytes: p.size, Records: p.records, Frames: p.frames, PrefixSHA256: foot.prefix, IndexSHA256: foot.index}
			copy(result.SHA256[:], p.physical.Sum(nil))
			return result, nil
		}
		h = make([]byte, FrameSize)
		copy(h, magic)
		if e = p.read(h[8:], false); e != nil {
			return result, e
		}
	}
}

type spooledMetadata struct {
	header, footer []byte
	index          io.ReadSeeker
	start, size    uint64
}

func (r *spooledMetadata) ReadAt(b []byte, off int64) (int, error) {
	if off < 0 {
		return 0, Corrupt
	}
	a := uint64(off)
	end, e := add(a, uint64(len(b)))
	if e != nil || end > r.size {
		return 0, Corrupt
	}
	if end <= HeaderSize {
		return copy(b, r.header[a:end]), nil
	}
	if a >= r.size-FooterSize {
		return copy(b, r.footer[a-(r.size-FooterSize):]), nil
	}
	if a < r.start || end > r.size-FooterSize {
		return 0, Corrupt
	}
	if _, e = r.index.Seek(int64(a-r.start), io.SeekStart); e != nil {
		return 0, e
	}
	return io.ReadFull(r.index, b)
}

// Close releases caller-provided temporary streams when a read is abandoned.
func (p *PacketReader) Close() error {
	p.body = nil
	p.contexts = nil
	if p.observed != nil {
		e := p.observed.Close()
		p.observed = nil
		return e
	}
	return nil
}
func (p *PacketReader) observe() error {
	f := p.current
	row := fields(uint32(1), f.ordinal, uint32(2), p.currentOffset, uint32(3), uint64(FrameSize)+f.c, uint32(4), f.first, uint32(5), uint64(f.count), uint32(6), f.u, uint32(7), f.c, uint32(8), f.digest[:])
	setTime(row, 9, p.currentTally.first)
	setTime(row, 10, p.currentTally.last)
	setTime(row, 11, p.currentTally.min)
	setTime(row, 12, p.currentTally.max)
	b, e := EncodeFields(row)
	if e != nil {
		return e
	}
	if p.observedBytes+uint64(len(b))+4 > p.limits.ScratchBytes {
		return LimitExceeded
	}
	if p.observed == nil {
		p.observed, e = p.factory()
		if e != nil {
			return e
		}
	}
	var h [4]byte
	le.PutUint32(h[:], uint32(len(b)))
	if e = writeFull(p.observed, h[:]); e != nil {
		return e
	}
	if e = writeFull(p.observed, b); e != nil {
		return e
	}
	p.observedBytes += uint64(len(b)) + 4
	return nil
}
func (p *PacketReader) compareObserved(m *MetadataReader) error {
	it, e := m.Iterate(p.ctx, 1)
	if e != nil {
		return e
	}
	if p.observed != nil {
		if _, e = p.observed.Seek(0, io.SeekStart); e != nil {
			return e
		}
	}
	for {
		row, e := it.Next()
		if e == io.EOF {
			break
		}
		if e != nil {
			return e
		}
		if p.observed == nil {
			return Corrupt
		}
		var h [4]byte
		if e = readFull(p.observed, h[:]); e != nil {
			return e
		}
		n := le.Uint32(h[:])
		if n > MaxRow {
			return Corrupt
		}
		b := make([]byte, n)
		if e = readFull(p.observed, b); e != nil {
			return e
		}
		observed, e := DecodeFields(b)
		if e != nil {
			return e
		}
		for k, v := range observed {
			if !bytes.Equal(v, row[k]) {
				return Corrupt
			}
		}
	}
	if p.observed != nil {
		var x [1]byte
		n, e := p.observed.Read(x[:])
		if n != 0 || e != io.EOF {
			return Corrupt
		}
	}
	return nil
}

// decodePacketRecord is shared by streaming reading and two-pass tail recovery.
// Returned fields own their inherited context bytes; callers may mutate them.
func decodePacketRecord(body []byte, cursor *int, contexts []Fields) (Record, error) {
	var zero Record
	if *cursor > len(body)-4 {
		return zero, Truncated
	}
	n := uint64(le.Uint32(body[*cursor:]))
	*cursor += 4
	if n == 0 || n > MaxRecord || n > uint64(len(body)-*cursor) {
		return zero, LimitExceeded
	}
	fields, e := DecodeFields(body[*cursor : *cursor+int(n)])
	if e != nil {
		return zero, e
	}
	*cursor += int(n)
	ref, e := uintAt(fields, 19)
	if e != nil || ref >= uint64(len(contexts)) {
		return zero, Corrupt
	}
	contextExtensions := Fields{}
	for k, v := range contexts[ref] {
		isAttribution := false
		for _, id := range attribution {
			if k == id {
				isAttribution = true
				break
			}
		}
		if isAttribution {
			if _, ok := fields[k]; !ok {
				fields[k] = append(Raw(nil), v...)
			}
		} else {
			contextExtensions[k] = append(Raw(nil), v...)
		}
	}
	delete(fields, 19)
	record := Record{Fields: fields, Context: contextExtensions}
	if e = ValidateRecord(record, true); e != nil {
		return zero, e
	}
	return record, nil
}
