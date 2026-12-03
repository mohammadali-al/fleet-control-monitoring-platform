package evidenceformat

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"sort"
)

// ScratchFactory provides private binary temporary streams. Close must remove or
// release each stream. The codec never chooses filesystem paths or activates data.
type Scratch interface {
	io.ReadWriteSeeker
	Close() error
}
type ScratchFactory func() (Scratch, error)
type diskBudget struct{ used, max, peak uint64 }

func (d *diskBudget) reserve(n uint64) error {
	v, e := add(d.used, n)
	if e != nil || v > d.max {
		return LimitExceeded
	}
	d.used = v
	if v > d.peak {
		d.peak = v
	}
	return nil
}

type run struct {
	s      Scratch
	size   uint64
	budget *diskBudget
}

func (r *run) close() {
	if r != nil && r.s != nil {
		_ = r.s.Close()
		r.budget.used -= r.size
		r.s = nil
	}
}

type sortItem struct{ k, v []byte }
type externalSort struct {
	ctx     context.Context
	factory ScratchFactory
	budget  *diskBudget
	memory  int
	items   []sortItem
	used    int
	levels  [32][MergeFanIn]*run
	counts  [32]int
	closed  bool
}

func newSort(ctx context.Context, f ScratchFactory, b *diskBudget, m int) *externalSort {
	return &externalSort{ctx: ctx, factory: f, budget: b, memory: m}
}
func (s *externalSort) put(k, v []byte) error {
	if e := check(s.ctx); e != nil {
		return e
	}
	if len(k)+len(v) > MaxRow {
		return LimitExceeded
	}
	n := len(k) + len(v) + 64
	if s.used+n > s.memory {
		if e := s.flush(); e != nil {
			return e
		}
	}
	s.items = append(s.items, sortItem{append([]byte(nil), k...), append([]byte(nil), v...)})
	s.used += n
	return nil
}
func (s *externalSort) newRun() (*run, error) {
	if s.factory == nil {
		return nil, LimitExceeded
	}
	f, e := s.factory()
	if e != nil {
		return nil, e
	}
	return &run{s: f, budget: s.budget}, nil
}
func (r *run) write(x sortItem) error {
	n := uint64(8 + len(x.k) + len(x.v))
	if e := r.budget.reserve(n); e != nil {
		return e
	}
	r.size += n
	var h [8]byte
	binary.LittleEndian.PutUint32(h[:4], uint32(len(x.k)))
	binary.LittleEndian.PutUint32(h[4:], uint32(len(x.v)))
	if e := writeFull(r.s, h[:]); e != nil {
		return e
	}
	if e := writeFull(r.s, x.k); e != nil {
		return e
	}
	return writeFull(r.s, x.v)
}
func readItem(r io.Reader) (sortItem, error) {
	var h [8]byte
	if _, e := io.ReadFull(r, h[:]); e != nil {
		return sortItem{}, e
	}
	k, v := binary.LittleEndian.Uint32(h[:4]), binary.LittleEndian.Uint32(h[4:])
	if uint64(k)+uint64(v) > MaxRow {
		return sortItem{}, Corrupt
	}
	x := sortItem{make([]byte, int(k)), make([]byte, int(v))}
	if _, e := io.ReadFull(r, x.k); e != nil {
		return x, e
	}
	_, e := io.ReadFull(r, x.v)
	return x, e
}
func (s *externalSort) flush() error {
	if len(s.items) == 0 {
		return nil
	}
	sort.Slice(s.items, func(i, j int) bool { return bytes.Compare(s.items[i].k, s.items[j].k) < 0 })
	r, e := s.newRun()
	if e != nil {
		return e
	}
	for _, x := range s.items {
		if e = r.write(x); e != nil {
			r.close()
			return e
		}
	}
	s.items = nil
	s.used = 0
	return s.place(r, 0)
}
func (s *externalSort) place(r *run, level int) error {
	if level >= len(s.levels) {
		r.close()
		return LimitExceeded
	}
	n := s.counts[level]
	s.levels[level][n] = r
	s.counts[level]++
	if s.counts[level] < MergeFanIn {
		return nil
	}
	rs := s.levels[level][:]
	out, e := s.merge(rs)
	for i := range s.levels[level] {
		s.levels[level][i] = nil
	}
	s.counts[level] = 0
	if e != nil {
		return e
	}
	return s.place(out, level+1)
}
func (s *externalSort) merge(rs []*run) (out *run, err error) {
	out, err = s.newRun()
	if err != nil {
		for _, r := range rs {
			r.close()
		}
		return nil, err
	}
	defer func() {
		for _, r := range rs {
			r.close()
		}
		if err != nil {
			out.close()
		}
	}()
	heads := make([]sortItem, len(rs))
	active := make([]bool, len(rs))
	for i, r := range rs {
		if _, err = r.s.Seek(0, io.SeekStart); err != nil {
			return out, err
		}
		heads[i], err = readItem(r.s)
		if err != nil && err != io.EOF {
			return out, err
		}
		active[i] = err == nil
	}
	for {
		if err = check(s.ctx); err != nil {
			return out, err
		}
		min := -1
		for i := range heads {
			if active[i] && (min < 0 || bytes.Compare(heads[i].k, heads[min].k) < 0) {
				min = i
			}
		}
		if min < 0 {
			break
		}
		if err = out.write(heads[min]); err != nil {
			return out, err
		}
		heads[min], err = readItem(rs[min].s)
		if err != nil && err != io.EOF {
			return out, err
		}
		active[min] = err == nil
	}
	err = nil
	return out, nil
}
func (s *externalSort) finish() (*run, error) {
	if e := s.flush(); e != nil {
		return nil, e
	}
	var acc *run
	for level := range s.levels {
		for i := 0; i < s.counts[level]; i++ {
			r := s.levels[level][i]
			s.levels[level][i] = nil
			if acc == nil {
				acc = r
			} else {
				out, e := s.merge([]*run{acc, r})
				if e != nil {
					return nil, e
				}
				acc = out
			}
		}
		s.counts[level] = 0
	}
	if acc == nil {
		var e error
		acc, e = s.newRun()
		if e != nil {
			return nil, e
		}
	}
	if _, e := acc.s.Seek(0, io.SeekStart); e != nil {
		acc.close()
		return nil, e
	}
	return acc, nil
}
func (s *externalSort) close() {
	s.items = nil
	for l := range s.levels {
		for i, r := range s.levels[l] {
			r.close()
			s.levels[l][i] = nil
		}
	}
}
func writeFull(w io.Writer, b []byte) error {
	n, e := w.Write(b)
	if e != nil {
		return e
	}
	if n != len(b) {
		return io.ErrShortWrite
	}
	return nil
}
