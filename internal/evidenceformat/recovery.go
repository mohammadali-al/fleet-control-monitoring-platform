package evidenceformat

import (
	"context"
	"errors"
	"io"
)

// Recovery describes only an explicitly owned unfinished writer. It is never a
// finalized-original verdict. Buffered/unframed loss remains unknown after crash.
type Recovery struct {
	Records, Blocks uint64
	UnknownLoss     bool
	TailError       error
}

// RecoverBlocks reuses the ordinary guarded reader/private decoder. A block is
// emitted only after its complete framing, hash, records and context validate.
// This API must not be used by normal startup on finalized objects.
func RecoverBlocks(ctx context.Context, r io.Reader, l Limits, s ScratchFactory, emit func(Record) error) (result Recovery, err error) {
	result.UnknownLoss = true
	p, e := NewPacketReader(ctx, r, l, s)
	if e != nil {
		return result, e
	}
	defer p.Close()

	for {
		_, e := p.Next()
		if e != nil {
			if e == io.EOF {
				return result, nil
			}
			if errors.Is(e, Corrupt) || errors.Is(e, Truncated) {
				result.TailError = e
				return result, nil
			}
			// Scratch/I/O/cancellation/operation limits must remain retryable.
			return result, e
		}
		if p.remaining != 0 {
			continue
		}
		// First pass has validated every record and exact end of this hashed block.
		// Keep the bounded decoded bytes/context once; never retain expanded records.
		contextBytes := int(le.Uint32(p.body))
		cursor := 4 + contextBytes
		for i := uint32(0); i < p.current.count; i++ {
			if e := check(ctx); e != nil {
				return result, e
			}
			rec, e := decodePacketRecord(p.body, &cursor, p.contexts)
			if e != nil {
				return result, e
			}
			if e = emit(rec); e != nil {
				return result, e
			}
			result.Records++
		}
		result.Blocks++
	}
}
