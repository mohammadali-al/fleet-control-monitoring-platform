package evidenceformat

import (
	"bytes"
	"context"
	"io"
)

// Query selects all-time session totals or exact whole-second half-open windows.
// A nil Session selects every bucket; an empty pointed string selects present empty.
type Query struct {
	Session  *string
	From, To *Timestamp
}
type QueryResult struct {
	Records, StoredBytes uint64
	FullBytes            Value[uint64]
	Complete             bool
}

func bucketMatches(f Fields, idKey uint32, session *string) (bool, error) {
	if session == nil {
		return true, nil
	}
	if idKey == 1 {
		v, e := Get[string](f, 1)
		if e != nil {
			return false, e
		}
		state, _ := Get[uint64](f, 2)
		return state.Value == 3 && v.Present && !v.Null && v.Value == *session, nil
	}
	return false, Corrupt
}
func addQuery(out *QueryResult, f Fields, keys [3]uint32) error {
	var e error
	n, e := uintAt(f, keys[0])
	if e != nil {
		return e
	}
	out.Records, e = add(out.Records, n)
	if e != nil {
		return e
	}
	n, e = uintAt(f, keys[1])
	if e != nil {
		return e
	}
	out.StoredBytes, e = add(out.StoredBytes, n)
	if e != nil {
		return e
	}
	v, e := Get[uint64](f, keys[2])
	if e != nil {
		return e
	}
	if !v.Present || v.Null {
		out.FullBytes.Null = true
	} else if !out.FullBytes.Null {
		out.FullBytes.Value, e = add(out.FullBytes.Value, v.Value)
	}
	return e
}
func (m *MetadataReader) Query(ctx context.Context, q Query) (QueryResult, error) {
	out := QueryResult{FullBytes: Value[uint64]{Present: true}, Complete: true}
	if q.From != nil {
		if _, e := q.From.Time(); e != nil {
			return out, e
		}
	}
	if q.To != nil {
		if _, e := q.To.Time(); e != nil {
			return out, e
		}
	}
	if q.From != nil && q.To != nil && q.From.Compare(*q.To) > 0 {
		return out, TimeRange
	}
	sessions, e := m.Iterate(ctx, 2)
	if e != nil {
		return out, e
	}
	fine := q.From != nil && q.From.Nanos != 0 || q.To != nil && q.To.Nanos != 0
	var includedAll = true
	var selectedRows uint64
	for {
		f, e := sessions.Next()
		if e == io.EOF {
			break
		}
		if e != nil {
			return out, e
		}
		match, e := bucketMatches(f, 1, q.Session)
		if e != nil {
			return out, e
		}
		if !match {
			continue
		}
		selectedRows++
		missing, _ := uintAt(f, 14)
		if missing > 0 && (q.From != nil || q.To != nil) {
			return out, MissingProvenance
		}
		min, _ := Get[Timestamp](f, 8)
		max, _ := Get[Timestamp](f, 9)
		outside := q.From != nil && max.Present && !max.Null && max.Value.Compare(*q.From) < 0 || q.To != nil && min.Present && !min.Null && min.Value.Compare(*q.To) >= 0
		if outside {
			continue
		}
		whole := (q.From == nil || min.Present && !min.Null && min.Value.Compare(*q.From) >= 0) && (q.To == nil || max.Present && !max.Null && max.Value.Compare(*q.To) < 0)
		if whole {
			if e = addQuery(&out, f, [3]uint32{3, 4, 5}); e != nil {
				return out, e
			}
		} else {
			includedAll = false
		}
	}
	if q.From == nil && q.To == nil || includedAll {
		return out, nil
	}
	if fine {
		return QueryResult{}, UnavailableGranularity
	}
	out = QueryResult{FullBytes: Value[uint64]{Present: true}, Complete: true}
	bins, e := m.Iterate(ctx, 4)
	if e != nil {
		return out, e
	}
	for {
		f, e := bins.Next()
		if e == io.EOF {
			break
		}
		if e != nil {
			return out, e
		}
		bucket, e := bucketFields(f[1])
		if e != nil {
			return out, e
		}
		match, e := bucketMatches(bucket, 1, q.Session)
		if e != nil {
			return out, e
		}
		if !match {
			continue
		}
		v, e := Get[int64](f, 2)
		if e != nil {
			return out, e
		}
		if q.From != nil && v.Value < q.From.Seconds || q.To != nil && v.Value >= q.To.Seconds {
			continue
		}
		if e = addQuery(&out, f, [3]uint32{3, 4, 5}); e != nil {
			return out, e
		}
	}
	_ = selectedRows
	return out, nil
}

// UnionFlows counts exact directional flow unions across sessions/segments/machines.
// It does not sum segment cardinalities. Machine identity must be known in every root.
func UnionFlows(ctx context.Context, readers []*MetadataReader, session *string, limits Limits, scratch ScratchFactory) (uint64, error) {
	l, e := limits.normalized()
	if e != nil {
		return 0, e
	}
	if scratch == nil {
		return 0, LimitExceeded
	}
	budget := diskBudget{max: l.ScratchBytes}
	s := newSort(ctx, scratch, &budget, l.SortMemory)
	defer s.close()
	var rows uint64
	for _, m := range readers {
		exact, e := Get[bool](m.Root, 16)
		if e != nil || !exact.Present || !exact.Value {
			return 0, MissingProvenance
		}
		machine, e := Get[string](m.Root, 2)
		if e != nil || !machine.Present || machine.Null {
			return 0, MissingProvenance
		}
		it, e := m.Iterate(ctx, 3)
		if e != nil {
			return 0, e
		}
		for {
			row, e := it.Next()
			if e == io.EOF {
				break
			}
			if e != nil {
				return 0, e
			}
			bucket, e := bucketFields(row[1])
			if e != nil {
				return 0, e
			}
			match, e := bucketMatches(bucket, 1, session)
			if e != nil {
				return 0, e
			}
			if !match {
				continue
			}
			var proto []Raw
			if e = dec.Unmarshal(row[2], &proto); e != nil || len(proto) != 2 {
				return 0, Corrupt
			}
			f := Fields{3: proto[0], 4: row[3], 5: row[4]}
			if n, _ := uintAt(f, 3); n == 254 {
				f[20] = proto[1]
			}
			key, e := flowIdentity(f)
			if e != nil {
				return 0, e
			}
			key, e = enc.Marshal([]any{machine.Value, Raw(key)})
			if e != nil {
				return 0, e
			}
			if e = s.put(key, nil); e != nil {
				return 0, e
			}
			rows++
			if rows > l.Rows {
				return 0, LimitExceeded
			}
		}
	}
	run, e := s.finish()
	if e != nil {
		return 0, e
	}
	defer run.close()
	var n uint64
	var prev []byte
	for {
		if e = check(ctx); e != nil {
			return 0, e
		}
		x, e := readItem(run.s)
		if e == io.EOF {
			break
		}
		if e != nil {
			return 0, e
		}
		if prev == nil || !bytes.Equal(prev, x.k) {
			n++
			prev = x.k
		}
	}
	return n, nil
}
