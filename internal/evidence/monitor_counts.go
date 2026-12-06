package evidence

import (
	"context"
	"errors"
	"time"

	f "github.com/mohammadali-al/fleet-control-monitoring-platform/internal/evidenceformat"
)

// MonitorCounts reads a session's total and aligned bins using only archive
// metadata. A nil count is unknown. A bin also carries the known lower bound.
type MonitorCounts struct {
	Archived bool
	Total    *int
	Bins     []MonitorCount
}

type MonitorCount struct {
	Packets int  `json:"packets"`
	Known   bool `json:"packets_known"`
}

// MonitorPacketCounts opens each relevant metadata index at most once.
// The caller can reuse the same segment inventory for several sessions.
func (a *Archive) MonitorPacketCounts(machine, session string, segs []ArchivedSegment, start time.Time, step time.Duration, bins int) MonitorCounts {
	out := MonitorCounts{Bins: make([]MonitorCount, bins)}
	for i := range out.Bins {
		out.Bins[i].Known = true
	}
	sel := Selector{Session: session}
	for _, seg := range segs {
		if seg.MembershipKnown && sel.hasSession(seg) {
			out.Archived = true
			break
		}
	}
	if !out.Archived {
		return out
	}
	total, known := 0, true
	ctx := context.Background()
	for _, seg := range segs {
		if seg.MembershipKnown && !sel.hasSession(seg) {
			continue
		}
		var metadata *f.MetadataReader
		var closeMetadata func()
		if seg.MembershipKnown && seg.Format == "fev" {
			metadata, closeMetadata, _ = a.openSegmentMetadata(ctx, machine, seg)
		}
		if metadata != nil {
			n, ok := monitorMetadataCount(ctx, metadata, session, time.Time{}, time.Time{})
			total, known = total+n, known && ok
		} else if seg.MembershipKnown && seg.Format != "fev" && len(seg.Sessions) <= 1 {
			total += seg.Records
		} else {
			known = false
		}
		for i := range out.Bins {
			from := start.Add(time.Duration(i) * step)
			to := from.Add(step)
			if !(Selector{From: from, To: to}).overlaps(seg) {
				continue
			}
			n, ok := monitorMetadataCount(ctx, metadata, session, from, to)
			out.Bins[i].Packets += n
			out.Bins[i].Known = out.Bins[i].Known && ok
		}
		if closeMetadata != nil {
			closeMetadata()
		}
	}
	if known {
		out.Total = &total
	}
	return out
}

func monitorMetadataCount(ctx context.Context, metadata *f.MetadataReader, session string, from, to time.Time) (int, bool) {
	if metadata == nil {
		return 0, false
	}
	a, err := timestampPtr(from)
	b, otherErr := timestampPtr(to)
	if errors.Join(err, otherErr) != nil {
		return 0, false
	}
	q, err := metadata.Query(ctx, f.Query{Session: &session, From: a, To: b})
	return int(q.Records), err == nil && q.Complete
}
