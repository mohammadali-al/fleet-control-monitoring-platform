package capture

import (
	f "github.com/mohammadali-al/fleet-control-monitoring-platform/internal/evidenceformat"
	"os"
	"sync"
)

// All codec readers/writers in one admitted session share the same finite lease.
// This also bounds simultaneous recovery-input and re-encoding scratch.
type nativeScratchPool struct {
	fault     func() error
	mu        sync.Mutex
	used, max uint64
}
type nativeScratch struct {
	*os.File
	pool   *nativeScratchPool
	size   uint64
	pos    int64
	closed bool
}

func (p *nativeScratchPool) factory(dir string) f.ScratchFactory {
	return func() (f.Scratch, error) {
		h, e := os.CreateTemp(dir, ".index-*.tmp")
		if e != nil {
			return nil, e
		}
		return &nativeScratch{File: h, pool: p}, nil
	}
}
func (s *nativeScratch) Write(b []byte) (int, error) {
	if s.pool.fault != nil {
		if e := s.pool.fault(); e != nil {
			return 0, e
		}
	}
	if s.pos < 0 || uint64(s.pos) > s.pool.max || uint64(len(b)) > s.pool.max-uint64(s.pos) {
		return 0, f.LimitExceeded
	}
	end := uint64(s.pos) + uint64(len(b))
	next := max(s.size, end)
	extra := next - s.size
	s.pool.mu.Lock()
	if s.pool.used+extra > s.pool.max {
		s.pool.mu.Unlock()
		return 0, f.LimitExceeded
	}
	s.pool.used += extra
	s.pool.mu.Unlock()
	n, e := s.File.Write(b)
	actual := max(s.size, uint64(s.pos)+uint64(n))
	s.pos += int64(n)
	s.pool.mu.Lock()
	s.pool.used -= next - actual
	s.pool.mu.Unlock()
	s.size = actual
	return n, e
}
func (s *nativeScratch) Read(b []byte) (int, error) {
	n, e := s.File.Read(b)
	s.pos += int64(n)
	return n, e
}
func (s *nativeScratch) Seek(off int64, whence int) (int64, error) {
	p, e := s.File.Seek(off, whence)
	if e == nil {
		s.pos = p
	}
	return p, e
}
func (s *nativeScratch) Close() error {
	if s.closed {
		return nil
	}
	s.closed = true
	e := s.File.Close()
	remove := os.Remove(s.Name())
	s.pool.mu.Lock()
	s.pool.used -= s.size
	s.pool.mu.Unlock()
	if e != nil {
		return e
	}
	return remove
}
