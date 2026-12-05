package capture

import (
	"errors"
	"sync"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/config"
)

var ErrAdmission = errors.New("capture: shared session/memory/scratch admission exhausted")

// Resources belongs to one worker lifetime, including all retired generations.
type Resources struct {
	mu              sync.Mutex
	groups          map[int]bool
	active          int
	nativeActive    int
	memory, scratch int64
	policy          config.StorageConfig
}

func NewResources() *Resources {
	return &Resources{groups: map[int]bool{}, policy: (config.StorageConfig{}).Defaults()}
}
func (r *Resources) Configure(s config.StorageConfig) {
	r.mu.Lock()
	r.policy = s.Defaults()
	r.mu.Unlock()
}
func (r *Resources) acquire(s config.StorageConfig, base int) (group int, release func(), err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s = s.Defaults()
	p := r.policy.Defaults()
	reserve := s.Reservation()
	scratch := int64(64 << 20)
	if scratch > s.ScratchBudgetBytes {
		scratch = s.ScratchBudgetBytes
	}
	if !s.Native() {
		reserve = 65536*int64(s.PacketQueuePackets) + (1 << 20)
		scratch = 0
	}
	if s.Native() && (r.nativeActive >= p.MaxActiveSessions || r.memory+reserve > p.MemoryBudgetBytes || r.scratch+scratch > p.ScratchBudgetBytes) {
		return 0, nil, ErrAdmission
	}
	if base == 0 {
		base = DefaultNFLOGGroupBase
	}
	group = -1
	for n := base; n < base+maxNFLOGGroups; n++ {
		if !r.groups[n] {
			group = n
			break
		}
	}
	if group < 0 {
		return 0, nil, ErrAdmission
	}
	r.groups[group] = true
	r.active++
	if s.Native() {
		r.nativeActive++
	}
	r.memory += reserve
	r.scratch += scratch
	var once sync.Once
	return group, func() {
		once.Do(func() {
			r.mu.Lock()
			delete(r.groups, group)
			r.active--
			if s.Native() {
				r.nativeActive--
			}
			r.memory -= reserve
			r.scratch -= scratch
			r.mu.Unlock()
		})
	}, nil
}
