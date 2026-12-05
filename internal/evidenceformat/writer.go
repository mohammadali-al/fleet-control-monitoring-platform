package evidenceformat

import (
	"context"
	"crypto/sha256"
	"hash"
	"io"

	"github.com/klauspost/compress/zstd"
)

type WriterOptions struct {
	Limits           Limits
	Legacy           bool
	CompressionLevel int
}
type Writer struct {
	ctx                                                 context.Context
	dst                                                 io.Writer
	header                                              Header
	opts                                                WriterOptions
	limits                                              Limits
	encoder                                             *zstd.Encoder
	budget                                              diskBudget
	input, sorted                                       *externalSort
	physical, prefix                                    hash.Hash
	size, frames, records, indexReserve, scratchReserve uint64
	tally                                               tally
	exactFlows                                          bool
	contexts                                            []Fields
	contextMap                                          map[string]uint64
	contextBytes                                        int
	block                                               []Raw
	blockBytes                                          int
	blockTally                                          tally
	err                                                 error
	done                                                bool
}

func NewWriter(ctx context.Context, dst io.Writer, h Header, o WriterOptions, scratch ScratchFactory) (*Writer, error) {
	l, e := o.Limits.normalized()
	if e != nil {
		return nil, e
	}
	if e = check(ctx); e != nil {
		return nil, e
	}
	if ctx == nil || dst == nil || scratch == nil {
		return nil, Corrupt
	}
	z, e := newEncoderLevel(o.CompressionLevel)
	if e != nil {
		return nil, e
	}
	w := &Writer{ctx: ctx, dst: dst, header: h, opts: o, limits: l, encoder: z, budget: diskBudget{max: l.ScratchBytes}, physical: sha256.New(), prefix: sha256.New(), tally: newTally(), blockTally: newTally(), exactFlows: true, indexReserve: MaxPage}
	w.input = newSort(ctx, scratch, &w.budget, l.SortMemory)
	w.sorted = newSort(ctx, scratch, &w.budget, l.SortMemory)
	if e = w.write(headerBytes(h), true); e != nil {
		_ = w.Abort()
		return nil, e
	}
	return w, nil
}
func (w *Writer) write(b []byte, prefix bool) error {
	if w.err != nil {
		return w.err
	}
	n, e := add(w.size, uint64(len(b)))
	if e != nil || n > w.limits.FileBytes {
		w.err = LimitExceeded
		return w.err
	}
	if e = writeFull(w.dst, b); e != nil {
		w.err = e
		return e
	}
	w.physical.Write(b)
	if prefix {
		w.prefix.Write(b)
	}
	w.size = n
	return nil
}

// Append either accepts the complete logical record or returns RollRequired before admission.
// A different error poisons the writer if prior admitted data could be affected.
func (w *Writer) Append(r Record) error {
	if w.done {
		return Unfinalized
	}
	if w.err != nil {
		return w.err
	}
	if e := check(w.ctx); e != nil {
		return e
	}
	if e := ValidateRecord(r, w.opts.Legacy); e != nil {
		return e
	}
	events, exact, e := summaryEvents(r, w.records)
	if e != nil {
		return e
	}
	var estimate uint64 = 1024
	for _, x := range events {
		estimate += uint64(len(x.k) + len(x.v) + 256)
	}
	next, e := add(w.indexReserve, estimate)
	if e != nil {
		return e
	}
	scratch, e := add(w.scratchReserve, estimate*8)
	if e != nil {
		return e
	}
	fileNeed, e := add(w.size, next+FooterSize+2*(FrameSize+MaxStored))
	if e != nil {
		return e
	}
	if next > w.limits.IndexBytes || scratch > w.limits.ScratchBytes || fileNeed > w.limits.FileBytes || w.records >= w.limits.Rows {
		return RollRequired
	}
	contextFields := r.Context.Clone()
	if contextFields == nil {
		contextFields = Fields{}
	}
	wire := r.Fields.Clone()
	for _, k := range attribution {
		if v, ok := wire[k]; ok {
			contextFields[k] = v
			delete(wire, k)
		}
	}
	ctxBytes, e := EncodeFields(contextFields)
	if e != nil {
		return e
	}
	if len(ctxBytes)+3 > MaxContextBytes {
		return LimitExceeded
	}
	if w.contextMap == nil {
		w.contextMap = map[string]uint64{}
	}
	ref, exists := w.contextMap[string(ctxBytes)]
	newContext := 0
	if !exists {
		ref = uint64(len(w.contexts))
		newContext = len(ctxBytes)
	}
	_ = wire.Set(19, ref)
	recordBytes, e := EncodeFields(wire)
	if e != nil {
		return e
	}
	if len(recordBytes) > MaxRecord {
		return LimitExceeded
	}
	size := 4 + w.blockBytes + 4 + len(recordBytes) + w.contextBytes + newContext + 16
	if len(w.block) > 0 && (size > w.limits.BlockTarget || size > MaxDecoded || len(w.block) >= MaxRecords || !exists && (len(w.contexts) >= MaxContexts || w.contextBytes+newContext+3 > MaxContextBytes)) {
		if e = w.FlushBlock(); e != nil {
			return e
		}
		ref = 0
		exists = false
		newContext = len(ctxBytes)
		_ = wire.Set(19, ref)
		recordBytes, e = EncodeFields(wire)
		if e != nil {
			return e
		}
	}
	if 4+4+len(recordBytes)+len(ctxBytes)+16 > MaxDecoded {
		return LimitExceeded
	}
	if !exists {
		if w.contextMap == nil {
			w.contextMap = map[string]uint64{}
		}
		w.contextMap[string(ctxBytes)] = ref
		w.contexts = append(w.contexts, contextFields)
		w.contextBytes += newContext
	}
	// From here on a failure poisons the writer; no accepted subset is advertised complete.
	for _, x := range events {
		if e = w.input.put(x.k, x.v); e != nil {
			w.err = e
			return e
		}
	}
	if e = w.tally.addRecord(r); e != nil {
		w.err = e
		return e
	}
	if e = w.blockTally.addRecord(r); e != nil {
		w.err = e
		return e
	}
	w.block = append(w.block, recordBytes)
	w.blockBytes += 4 + len(recordBytes)
	w.records++
	w.indexReserve = next
	w.scratchReserve = scratch
	w.exactFlows = w.exactFlows && exact
	return nil
}
func (w *Writer) FlushBlock() error {
	if w.done {
		return Unfinalized
	}
	if w.err != nil {
		return w.err
	}
	if e := check(w.ctx); e != nil {
		return e
	}
	if len(w.block) == 0 {
		return nil
	}
	contexts, e := enc.Marshal(w.contexts)
	if e != nil {
		return e
	}
	if len(contexts) > MaxContextBytes {
		return LimitExceeded
	}
	body := make([]byte, 0, 4+len(contexts)+w.blockBytes)
	writeU32(&body, uint32(len(contexts)))
	body = append(body, contexts...)
	for _, b := range w.block {
		writeU32(&body, uint32(len(b)))
		body = append(body, b...)
	}
	if len(body) > MaxDecoded {
		w.err = LimitExceeded
		return w.err
	}
	compressed := w.encoder.EncodeAll(body, nil)
	if e = GuardZstd(compressed, uint64(len(body))); e != nil {
		w.err = e
		return e
	}
	d := sha256.Sum256(compressed)
	f := frame{1, w.frames, w.records - uint64(len(w.block)), uint32(len(w.block)), uint64(len(compressed)), uint64(len(body)), d}
	start := w.size
	if e = w.write(frameBytes(f), true); e != nil {
		return e
	}
	if e = w.write(compressed, true); e != nil {
		return e
	}
	row := fields(uint32(1), f.ordinal, uint32(2), start, uint32(3), uint64(FrameSize)+f.c, uint32(4), f.first, uint32(5), uint64(f.count), uint32(6), f.u, uint32(7), f.c, uint32(8), d[:])
	setTime(row, 9, w.blockTally.first)
	setTime(row, 10, w.blockTally.last)
	setTime(row, 11, w.blockTally.min)
	setTime(row, 12, w.blockTally.max)
	b, e := EncodeFields(row)
	if e != nil {
		w.err = e
		return e
	}
	k := make([]byte, 9)
	k[0] = 1
	for i := 0; i < 8; i++ {
		k[8-i] = byte(w.frames >> uint(i*8))
	}
	if e = w.input.put(k, b); e != nil {
		w.err = e
		return e
	}
	w.frames++
	w.block = nil
	w.blockBytes = 0
	w.contexts = nil
	w.contextMap = nil
	w.contextBytes = 0
	w.blockTally = newTally()
	return nil
}
func (w *Writer) Abort() error {
	if w.done {
		return nil
	}
	w.done = true
	w.input.close()
	w.sorted.close()
	return w.encoder.Close()
}
func (w *Writer) Finalize(meta Metadata) (result Finalized, err error) {
	if w.done {
		return result, Unfinalized
	}
	defer func() {
		if err != nil {
			w.err = err
		}
		_ = w.Abort()
	}()
	if err = w.FlushBlock(); err != nil {
		return result, err
	}
	if meta.Completeness == 0 {
		meta.Completeness = 3
	}
	if meta.Completeness > 3 {
		return result, UnsupportedEnum
	}
	if meta.Policy != nil {
		if err = validatePolicy(meta.Policy); err != nil {
			return result, err
		}
	}
	if meta.Provenance != nil {
		var ordinal uint64
		for {
			if err = check(w.ctx); err != nil {
				return result, err
			}
			f, e := meta.Provenance(w.ctx)
			if e == io.EOF {
				break
			}
			if e != nil {
				return result, e
			}
			if e = validateProvenance(f, true); e != nil {
				return result, e
			}
			b, e := EncodeFields(f)
			if e != nil {
				return result, e
			}
			key := make([]byte, 9)
			key[0] = 5
			for i := 0; i < 8; i++ {
				key[8-i] = byte(ordinal >> uint(i*8))
			}
			if e = w.input.put(key, b); e != nil {
				return result, e
			}
			ordinal++
			if ordinal > w.limits.Rows {
				return result, LimitExceeded
			}
		}
	}
	if err = reduceSummary(w.ctx, w.input, w.sorted); err != nil {
		return result, err
	}
	run, e := w.sorted.finish()
	if e != nil {
		return result, e
	}
	defer run.close()
	start := w.size
	indexHash := sha256.New()
	var pages uint64
	streams := []Fields{}
	var pageRows []Raw
	var pageBytes int
	var kind byte
	var streamStart, streamPages, streamRows, streamBytes uint64
	streamHash := sha256.New()
	emit := func(next bool) error {
		if len(pageRows) == 0 {
			return nil
		}
		var link any
		if next {
			link = pages + 1
		}
		page := fields(uint32(1), uint64(kind), uint32(2), uint64(1), uint32(3), uint64(0), uint32(4), pages, uint32(5), pageRows, uint32(6), link)
		if meta.PageExtensions != nil {
			extra, e := meta.PageExtensions(w.ctx, uint64(kind), pages)
			if e != nil {
				return e
			}
			if e = mergeExtensions(page, extra, ids(6, 254)); e != nil {
				return e
			}
		}
		body, e := EncodeFields(page)
		if e != nil {
			return e
		}
		if len(body) > MaxPage {
			return LimitExceeded
		}
		d := sha256.Sum256(body)
		fr := frame{typ: 2, ordinal: w.frames + pages, count: uint32(len(pageRows)), c: uint64(len(body)), u: uint64(len(body)), digest: d}
		head := frameBytes(fr)
		if w.size-start+uint64(len(head)+len(body)) > w.limits.IndexBytes {
			return LimitExceeded
		}
		if e = w.write(head, false); e != nil {
			return e
		}
		if e = w.write(body, false); e != nil {
			return e
		}
		indexHash.Write(head)
		indexHash.Write(body)
		streamHash.Write(head)
		streamHash.Write(body)
		streamPages++
		streamRows += uint64(len(pageRows))
		streamBytes += uint64(len(head) + len(body))
		pages++
		pageRows = nil
		pageBytes = 0
		return nil
	}
	endStream := func() error {
		if kind == 0 {
			return nil
		}
		if e := emit(false); e != nil {
			return e
		}
		d := streamHash.Sum(nil)
		streams = append(streams, fields(uint32(1), uint64(kind), uint32(2), streamStart, uint32(3), streamPages, uint32(4), streamRows, uint32(5), streamBytes, uint32(6), d))
		streamHash.Reset()
		streamPages = 0
		streamRows = 0
		streamBytes = 0
		return nil
	}
	for {
		if err = check(w.ctx); err != nil {
			return result, err
		}
		x, e := readItem(run.s)
		if e == io.EOF {
			break
		}
		if e != nil {
			return result, e
		}
		if len(x.k) == 0 || x.k[0] < 1 || x.k[0] > 5 {
			return result, Corrupt
		}
		if kind != x.k[0] {
			if err = endStream(); err != nil {
				return result, err
			}
			kind = x.k[0]
			streamStart = w.size
		}
		if pageBytes+len(x.v)+128 > MaxPage || len(pageRows) >= 16384 {
			if err = emit(true); err != nil {
				return result, err
			}
		}
		if meta.RowExtensions != nil {
			row, e := DecodeFields(x.v)
			if e != nil {
				return result, e
			}
			extra, e := meta.RowExtensions(w.ctx, uint64(kind), row.Clone())
			if e != nil {
				return result, e
			}
			if e = mergeExtensions(row, extra, indexKnown(uint64(kind))); e != nil {
				return result, e
			}
			x.v, e = EncodeFields(row)
			if e != nil {
				return result, e
			}
			if len(x.v) > MaxRow {
				return result, LimitExceeded
			}
			if pageBytes+len(x.v)+128 > MaxPage && len(pageRows) > 0 {
				if e = emit(true); e != nil {
					return result, e
				}
			}
		}
		pageRows = append(pageRows, Raw(x.v))
		pageBytes += len(x.v)
	}
	if err = endStream(); err != nil {
		return result, err
	}
	root := fields(uint32(1), w.header.LogicalID[:], uint32(3), w.records, uint32(4), w.tally.stored, uint32(11), meta.Completeness, uint32(13), streams, uint32(14), []uint64{1, 0}, uint32(15), true, uint32(16), w.exactFlows, uint32(17), uint64(1), uint32(18), start-HeaderSize, uint32(19), []uint64{1, 0}, uint32(20), w.tally.missing)
	if meta.Machine.Present {
		if meta.Machine.Null {
			_ = root.Set(2, nil)
		} else {
			_ = root.Set(2, meta.Machine.Value)
		}
	}
	if meta.Dropped.Present && !meta.Dropped.Null {
		_ = root.Set(10, meta.Dropped.Value)
	} else {
		_ = root.Set(10, nil)
	}
	if meta.Policy == nil {
		_ = root.Set(12, nil)
	} else {
		_ = root.Set(12, meta.Policy)
	}
	setFull(root, 5, w.tally)
	setTime(root, 6, w.tally.first)
	setTime(root, 7, w.tally.last)
	setTime(root, 8, w.tally.min)
	setTime(root, 9, w.tally.max)
	if e = mergeExtensions(root, meta.RootExtensions, ids(20)); e != nil {
		return result, e
	}
	rootPage := fields(uint32(1), uint64(6), uint32(2), uint64(1), uint32(3), uint64(0), uint32(4), pages, uint32(5), []Fields{root}, uint32(6), nil)
	if e = mergeExtensions(rootPage, meta.RootPageExtensions, ids(6, 254)); e != nil {
		return result, e
	}
	rootBody, e := EncodeFields(rootPage)
	if e != nil {
		return result, e
	}
	d := sha256.Sum256(rootBody)
	head := frameBytes(frame{typ: 2, ordinal: w.frames + pages, count: 1, c: uint64(len(rootBody)), u: uint64(len(rootBody)), digest: d})
	if w.size-start+uint64(len(head)+len(rootBody)) > w.limits.IndexBytes {
		return result, LimitExceeded
	}
	if err = w.write(head, false); err != nil {
		return result, err
	}
	if err = w.write(rootBody, false); err != nil {
		return result, err
	}
	indexHash.Write(head)
	indexHash.Write(rootBody)
	pages++
	var prefix, index Digest
	copy(prefix[:], w.prefix.Sum(nil))
	copy(index[:], indexHash.Sum(nil))
	foot := footer{w.size + FooterSize, start, w.size - start, w.frames, w.records, pages, prefix, index, d}
	if err = w.write(footerBytes(foot), false); err != nil {
		return result, err
	}
	result = Finalized{Bytes: w.size, Records: w.records, Frames: w.frames, PrefixSHA256: prefix, IndexSHA256: index}
	copy(result.SHA256[:], w.physical.Sum(nil))
	return result, nil
}
