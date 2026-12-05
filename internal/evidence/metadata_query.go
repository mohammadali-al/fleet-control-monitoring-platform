package evidence

import (
	"context"
	"errors"
	"time"

	f "github.com/mohammadali-al/fleet-control-monitoring-platform/internal/evidenceformat"
	st "github.com/mohammadali-al/fleet-control-monitoring-platform/internal/evidencestore"
)

// SessionTotals is a session's record/payload summary over an optional time
// window, computed from binary container metadata only (no packet-record
// decode). Known is false when any contributing object cannot answer exactly —
// a byte-preserved legacy object, a segment whose membership is not yet
// attributed (so it could still hold the session), or a sub-second window finer
// than the whole-second index supports. A caller must then present the figure
// as unavailable/incomplete rather than a zero or an invented exact total; the
// accumulated fields remain a known lower bound.
type SessionTotals struct {
	Records        int
	FullBytes      int64
	FullBytesKnown bool
	Known          bool
}

// openSegmentMetadata opens the bounded metadata/index reader for a finalized
// container. The returned closer releases the file handle and the private
// scratch dir. It never opens a packet-record decoder.
func (a *Archive) openSegmentMetadata(ctx context.Context, machine string, seg ArchivedSegment) (*f.MetadataReader, func(), error) {
	h, err := a.OpenSegment(machine, seg)
	if err != nil {
		return nil, nil, err
	}
	dir, cleanup, err := exportScratch()
	if err != nil {
		h.Close()
		return nil, nil, err
	}
	m, err := f.OpenMetadata(ctx, h, seg.Bytes, f.Limits{}, st.Scratch(dir))
	if err != nil {
		h.Close()
		cleanup()
		return nil, nil, err
	}
	return m, func() { h.Close(); cleanup() }, nil
}

func timestampPtr(t time.Time) (*f.Timestamp, error) {
	if t.IsZero() {
		return nil, nil
	}
	ts, err := f.FromTime(t)
	if err != nil {
		return nil, err
	}
	return &ts, nil
}

// SessionTotalsFor sums, from binary metadata only, the records and full-payload
// bytes a session has on one machine within an optional [from,to) window (either
// bound may be zero for open-ended). See SessionTotals for the meaning of Known.
func (a *Archive) SessionTotalsFor(machine, session string, from, to time.Time) (SessionTotals, error) {
	out := SessionTotals{Known: true, FullBytesKnown: true}
	segs, err := a.Segments(machine)
	if err != nil {
		return out, err
	}
	ctx := context.Background()
	sel := Selector{Session: session, From: from, To: to}
	fromPtr, err := timestampPtr(from)
	if err != nil {
		return out, err
	}
	toPtr, err := timestampPtr(to)
	if err != nil {
		return out, err
	}
	for _, seg := range segs {
		if !sel.overlaps(seg) {
			continue
		}
		if !seg.MembershipKnown {
			// Could still hold the session; attributing it would need a decode.
			out.Known = false
			continue
		}
		if !sel.hasSession(seg) {
			continue
		}
		if seg.Format != "fev" {
			// A classic NDJSON segment carries a whole-segment record count in the
			// manifest (authoritative metadata, not a decode). That count is the
			// exact per-session count only for a single-session segment and only
			// for an all-time query — sub-record time filtering or splitting a
			// shared segment would require decoding, which stays an export. Legacy
			// metadata has no per-session payload-byte total.
			single := len(seg.Sessions) <= 1
			if from.IsZero() && to.IsZero() && single {
				out.Records += seg.Records
				out.FullBytesKnown = false
			} else {
				out.Known = false
			}
			continue
		}
		qr, e := a.querySegment(ctx, machine, seg, session, fromPtr, toPtr)
		if errors.Is(e, f.UnavailableGranularity) || errors.Is(e, f.MissingProvenance) {
			out.Known = false
			continue
		}
		if e != nil {
			return out, e
		}
		out.Records += int(qr.Records)
		if qr.FullBytes.Present && !qr.FullBytes.Null {
			out.FullBytes += int64(qr.FullBytes.Value)
		} else {
			out.FullBytesKnown = false
		}
		if !qr.Complete {
			out.Known = false
		}
	}
	return out, nil
}

func (a *Archive) querySegment(ctx context.Context, machine string, seg ArchivedSegment, session string, from, to *f.Timestamp) (f.QueryResult, error) {
	m, closer, err := a.openSegmentMetadata(ctx, machine, seg)
	if err != nil {
		return f.QueryResult{}, err
	}
	defer closer()
	s := session
	return m.Query(ctx, f.Query{Session: &s, From: from, To: to})
}

// SessionFlows counts the exact directional flow union of a session on one
// machine, from binary metadata only (UnionFlows, never a packet decode). known
// is false when any contributing object cannot be included exactly — a legacy
// object, unattributed membership, or metadata without exact flow identities.
func (a *Archive) SessionFlows(machine, session string) (flows int, known bool, err error) {
	segs, err := a.Segments(machine)
	if err != nil {
		return 0, false, err
	}
	ctx := context.Background()
	sel := Selector{Session: session}
	known = true
	var readers []*f.MetadataReader
	var closers []func()
	defer func() {
		for _, c := range closers {
			c()
		}
	}()
	for _, seg := range segs {
		if !seg.MembershipKnown {
			known = false
			continue
		}
		if !sel.hasSession(seg) {
			continue
		}
		if seg.Format != "fev" {
			known = false
			continue
		}
		m, closer, e := a.openSegmentMetadata(ctx, machine, seg)
		if e != nil {
			return 0, false, e
		}
		readers = append(readers, m)
		closers = append(closers, closer)
	}
	if len(readers) == 0 {
		return 0, known, nil
	}
	s := session
	dir, cleanup, err := exportScratch()
	if err != nil {
		return 0, false, err
	}
	defer cleanup()
	n, e := f.UnionFlows(ctx, readers, &s, f.Limits{}, st.Scratch(dir))
	if errors.Is(e, f.MissingProvenance) || errors.Is(e, f.UnavailableGranularity) {
		return 0, false, nil
	}
	if e != nil {
		return 0, false, e
	}
	return int(n), known, nil
}
