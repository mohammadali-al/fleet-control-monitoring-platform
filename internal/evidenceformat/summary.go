package evidenceformat

import (
	"bytes"
	"context"
	"io"
)

type tally struct {
	records, stored, full, missing uint64
	fullKnown                      bool
	first, last, min, max          *Timestamp
}

func newTally() tally { return tally{fullKnown: true} }
func (a *tally) addRecord(r Record) error {
	var e error
	a.records, e = add(a.records, 1)
	if e != nil {
		return e
	}
	b, e := Get[[]byte](r.Fields, 13)
	if e != nil {
		return e
	}
	a.stored, e = add(a.stored, uint64(len(b.Value)))
	if e != nil {
		return e
	}
	n, e := Get[uint64](r.Fields, 11)
	if e != nil {
		return e
	}
	if !n.Present || n.Null {
		a.fullKnown = false
	} else {
		a.full, e = add(a.full, n.Value)
		if e != nil {
			return e
		}
	}
	t, e := Get[Timestamp](r.Fields, 2)
	if e != nil {
		return e
	}
	if !t.Present || t.Null {
		a.last = nil
		a.missing, e = add(a.missing, 1)
		return e
	}
	v := t.Value
	if a.records == 1 {
		a.first = &v
	}
	a.last = &v
	if a.min == nil || v.Compare(*a.min) < 0 {
		a.min = &v
	}
	if a.max == nil || v.Compare(*a.max) > 0 {
		a.max = &v
	}
	return nil
}
func setTime(f Fields, k uint32, t *Timestamp) {
	if t == nil {
		_ = f.Set(k, nil)
	} else {
		_ = f.Set(k, *t)
	}
}
func setFull(f Fields, k uint32, a tally) {
	if a.fullKnown {
		_ = f.Set(k, a.full)
	} else {
		_ = f.Set(k, nil)
	}
}
func sessionBucket(f Fields) ([]byte, error) {
	state := uint64(1)
	var value any
	if v, ok := f[1]; ok {
		state = 2
		if !null(f, 1) {
			state = 3
			var s string
			if e := dec.Unmarshal(v, &s); e != nil {
				return nil, Corrupt
			}
			value = s
		}
	}
	return enc.Marshal([]any{state, value})
}
func bucketFields(bucket []byte) (Fields, error) {
	var a []Raw
	if e := dec.Unmarshal(bucket, &a); e != nil || len(a) != 2 {
		return nil, Corrupt
	}
	return Fields{1: a[1], 2: a[0]}, nil
}
func flowIdentity(f Fields) ([]byte, error) {
	p, e := protocolText(f)
	if e != nil {
		return nil, e
	}
	src, e := Get[Fields](f, 4)
	if e != nil || !src.Present || src.Null {
		return nil, MissingProvenance
	}
	dst, e := Get[Fields](f, 5)
	if e != nil || !dst.Present || dst.Null {
		return nil, MissingProvenance
	}
	s, e := EndpointText(src.Value)
	if e != nil {
		return nil, e
	}
	d, e := EndpointText(dst.Value)
	if e != nil {
		return nil, e
	}
	return enc.Marshal([]string{p, s, d})
}

// summaryEvents returns at most three bounded rows; its exact upper size reserves admission.
func summaryEvents(r Record, ordinal uint64) ([]sortItem, bool, error) {
	bucket, e := sessionBucket(r.Fields)
	if e != nil {
		return nil, false, e
	}
	t := newTally()
	if e = t.addRecord(r); e != nil {
		return nil, false, e
	}
	f, e := bucketFields(bucket)
	if e != nil {
		return nil, false, e
	}
	_ = f.Set(3, uint64(1))
	_ = f.Set(4, t.stored)
	setFull(f, 5, t)
	setTime(f, 6, t.first)
	setTime(f, 7, t.last)
	setTime(f, 8, t.min)
	setTime(f, 9, t.max)
	_ = f.Set(10, nil)
	_ = f.Set(11, uint64(3))
	_ = f.Set(12, nil)
	_ = f.Set(13, ordinal)
	_ = f.Set(14, t.missing)
	b, e := EncodeFields(f)
	if e != nil {
		return nil, false, e
	}
	key := append([]byte{2}, bucket...)
	out := []sortItem{{key, b}}
	exact := true
	flow, e := flowIdentity(r.Fields)
	if e != nil {
		exact = false
	} else {
		proto, _ := Get[uint64](r.Fields, 3)
		var text any
		if proto.Value == 254 {
			v, _ := Get[string](r.Fields, 20)
			text = v.Value
		}
		g := fields(uint32(1), Raw(bucket), uint32(2), []any{proto.Value, text}, uint32(5), uint64(1), uint32(6), t.stored)
		g[3] = append(Raw(nil), r.Fields[4]...)
		g[4] = append(Raw(nil), r.Fields[5]...)
		setFull(g, 7, t)
		setTime(g, 8, t.min)
		setTime(g, 9, t.max)
		v, e := EncodeFields(g)
		if e != nil {
			return nil, false, e
		}
		k, e := enc.Marshal([]Raw{Raw(bucket), Raw(flow)})
		if e != nil {
			return nil, false, e
		}
		out = append(out, sortItem{append([]byte{3}, k...), v})
	}
	ts, e := Get[Timestamp](r.Fields, 2)
	if e != nil {
		return nil, false, e
	}
	if ts.Present && !ts.Null {
		g := fields(uint32(1), Raw(bucket), uint32(2), ts.Value.Seconds, uint32(3), uint64(1), uint32(4), t.stored)
		setFull(g, 5, t)
		v, e := EncodeFields(g)
		if e != nil {
			return nil, false, e
		}
		prefix := make([]byte, len(bucket)+8)
		copy(prefix, bucket)
		biased := uint64(ts.Value.Seconds) ^ (uint64(1) << 63)
		for i := 0; i < 8; i++ {
			prefix[len(prefix)-1-i] = byte(biased >> uint(i*8))
		}
		k, e := prefix, error(nil)
		if e != nil {
			return nil, false, e
		}
		out = append(out, sortItem{append([]byte{4}, k...), v})
	}
	for _, x := range out {
		if len(x.k)+len(x.v)+256 > MaxRow {
			return nil, false, LimitExceeded
		}
	}
	return out, exact, nil
}
func combineRows(kind byte, a, b Fields) error {
	sums := []uint32{}
	nullable := uint32(0)
	switch kind {
	case 2:
		sums = []uint32{3, 4, 14}
		nullable = 5
	case 3:
		sums = []uint32{5, 6}
		nullable = 7
	case 4:
		sums = []uint32{3, 4}
		nullable = 5
	default:
		return Corrupt
	}
	for _, k := range sums {
		u, e := uintAt(a, k)
		if e != nil {
			return e
		}
		v, e := uintAt(b, k)
		if e != nil {
			return e
		}
		n, e := add(u, v)
		if e != nil {
			return e
		}
		_ = a.Set(k, n)
	}
	if null(a, nullable) || null(b, nullable) {
		_ = a.Set(nullable, nil)
	} else {
		u, e := uintAt(a, nullable)
		if e != nil {
			return e
		}
		v, e := uintAt(b, nullable)
		if e != nil {
			return e
		}
		n, e := add(u, v)
		if e != nil {
			return e
		}
		_ = a.Set(nullable, n)
	}
	if kind == 2 {
		ao, _ := uintAt(a, 13)
		bo, _ := uintAt(b, 13)
		if bo < ao {
			a[6] = b[6]
			_ = a.Set(13, bo)
		} // last ordinal is temporarily key 100, removed before publication.
		al := ao
		bl := bo
		if v, ok := a[100]; ok {
			_ = dec.Unmarshal(v, &al)
		}
		if v, ok := b[100]; ok {
			_ = dec.Unmarshal(v, &bl)
		}
		if bl > al {
			a[7] = b[7]
			_ = a.Set(100, bl)
		} else {
			_ = a.Set(100, al)
		}
	}
	pairs := [][2]uint32{}
	if kind == 2 {
		pairs = [][2]uint32{{8, 0}, {9, 1}}
	} else if kind == 3 {
		pairs = [][2]uint32{{8, 0}, {9, 1}}
	}
	for _, p := range pairs {
		k := p[0]
		av, e := Get[Timestamp](a, k)
		if e != nil {
			return e
		}
		bv, e := Get[Timestamp](b, k)
		if e != nil {
			return e
		}
		if bv.Present && !bv.Null && (av.Null || !av.Present || p[1] == 0 && bv.Value.Compare(av.Value) < 0 || p[1] == 1 && bv.Value.Compare(av.Value) > 0) {
			a[k] = b[k]
		}
	}
	return nil
}

// reduceSummary externally sorts and coalesces exact keys; sessions are then ordered by first occurrence.
func reduceSummary(ctx context.Context, input *externalSort, output *externalSort) error {
	r, e := input.finish()
	if e != nil {
		return e
	}
	defer r.close()
	var pending sortItem
	var fieldsPending Fields
	emit := func() error {
		if pending.k == nil {
			return nil
		}
		kind := pending.k[0]
		key := pending.k
		if kind == 2 {
			ord, e := uintAt(fieldsPending, 13)
			if e != nil {
				return e
			}
			delete(fieldsPending, 100)
			key = make([]byte, 9)
			key[0] = 2
			for i := 0; i < 8; i++ {
				key[8-i] = byte(ord >> uint(i*8))
			}
		}
		b, e := EncodeFields(fieldsPending)
		if e != nil {
			return e
		}
		return output.put(key, b)
	}
	for {
		if e = check(ctx); e != nil {
			return e
		}
		x, e := readItem(r.s)
		if e == io.EOF {
			break
		}
		if e != nil {
			return e
		}
		f, e := DecodeFields(x.v)
		if e != nil {
			return e
		}
		if pending.k != nil && bytes.Equal(pending.k, x.k) && x.k[0] >= 2 && x.k[0] <= 4 {
			if e = combineRows(x.k[0], fieldsPending, f); e != nil {
				return e
			}
			continue
		}
		if e = emit(); e != nil {
			return e
		}
		pending = x
		fieldsPending = f
	}
	return emit()
}
