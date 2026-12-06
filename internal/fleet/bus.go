package fleet

import (
	"sync"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/exec"
)

// Event kinds published on the bus.
const (
	EventMachine        = "machine"         // a machine's state or registry entry changed
	EventMachineRemoved = "machine_removed" // a machine's registry entry was permanently deleted
	EventExec           = "exec"            // a command or shell event from a machine's queue
	EventManeuver       = "maneuver"        // a maneuver run changed state or agent ACK/status updated
)

// Event is one thing the panel may want to push to a browser.
type Event struct {
	Kind    string
	Machine string
	// Info is set for EventMachine.
	Info *MachineInfo
	// Exec is set for EventExec (queued, running, refused, chunk, exited).
	Exec *exec.Event
	// Maneuver is set for EventManeuver.
	Maneuver *ManeuverRun
}

// subBuffer is how many events a subscriber may lag behind before it is
// dropped. A dropped subscriber's channel is closed; it must resubscribe and
// refetch its state (the panel's WebSocket handlers close the socket, and the
// page reconnects and reloads).
const subBuffer = 4096

// Bus fans events out to subscribers without ever blocking the publisher
// (publishers run on the channel read loop).
type Bus struct {
	mu    sync.Mutex
	subs  map[*Subscription]struct{}
	dirty map[*DirtySubscription]struct{}
}

// Subscription is one subscriber. Read events from C; C is closed when the
// subscription is closed or dropped for lagging (see Dropped).
type Subscription struct {
	C chan Event

	bus     *Bus
	filter  func(Event) bool
	dropped bool
}

func newBus() *Bus {
	return &Bus{subs: map[*Subscription]struct{}{}, dirty: map[*DirtySubscription]struct{}{}}
}

// Subscribe registers a subscriber. filter may be nil (everything).
func (b *Bus) Subscribe(filter func(Event) bool) *Subscription {
	return b.SubscribeBounded(filter, subBuffer)
}

// SubscribeBounded allows consumers that can reset to use a smaller event queue.
func (b *Bus) SubscribeBounded(filter func(Event) bool, limit int) *Subscription {
	s := &Subscription{C: make(chan Event, limit), bus: b, filter: filter}
	b.mu.Lock()
	b.subs[s] = struct{}{}
	b.mu.Unlock()
	return s
}

// Close unsubscribes. It is safe to call more than once.
func (s *Subscription) Close() {
	s.bus.mu.Lock()
	defer s.bus.mu.Unlock()
	if _, ok := s.bus.subs[s]; ok {
		delete(s.bus.subs, s)
		close(s.C)
	}
}

// Dropped reports whether the subscription was closed because it fell too far
// behind (as opposed to being closed by its owner).
func (s *Subscription) Dropped() bool {
	s.bus.mu.Lock()
	defer s.bus.mu.Unlock()
	return s.dropped
}

func (b *Bus) publish(ev Event) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.markDirty(ev.Kind, ev.Machine)
	for s := range b.subs {
		if s.filter != nil && !s.filter(ev) {
			continue
		}
		select {
		case s.C <- ev:
		default:
			s.dropped = true
			delete(b.subs, s)
			close(s.C)
		}
	}
}

// DirtySubscription coalesces keys without retaining event payloads. An
// overflow discards the batch and requires a full authoritative read.
type DirtySubscription struct {
	Wake <-chan struct{}

	bus      *Bus
	wake     chan struct{}
	match    func(kind, key string) (string, bool)
	keys     map[string]struct{}
	overflow bool
}

const dirtyKeyLimit = 1024

// SubscribeDirty registers before the caller's initial source read. match
// runs under the Bus lock and must only match or transform the supplied key.
func (b *Bus) SubscribeDirty(match func(kind, key string) (string, bool)) *DirtySubscription {
	wake := make(chan struct{}, 1)
	s := &DirtySubscription{Wake: wake, wake: wake, bus: b, match: match}
	b.mu.Lock()
	b.dirty[s] = struct{}{}
	b.mu.Unlock()
	return s
}

func (s *DirtySubscription) Close() {
	s.bus.mu.Lock()
	delete(s.bus.dirty, s)
	s.bus.mu.Unlock()
}

func (s *DirtySubscription) Take() (keys []string, rebuild bool) {
	s.bus.mu.Lock()
	defer s.bus.mu.Unlock()
	select {
	case <-s.wake:
	default:
	}
	for key := range s.keys {
		keys = append(keys, key)
	}
	rebuild = s.overflow
	s.keys, s.overflow = nil, false
	return keys, rebuild
}

// WakePending preserves a pending batch when a worker stops after receiving
// its wake signal but before taking the keys.
func (s *DirtySubscription) WakePending() {
	s.bus.mu.Lock()
	defer s.bus.mu.Unlock()
	if len(s.keys) != 0 || s.overflow {
		s.signal()
	}
}

func (s *DirtySubscription) signal() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *DirtySubscription) Overflowed() bool {
	s.bus.mu.Lock()
	defer s.bus.mu.Unlock()
	return s.overflow
}

// MarkDirty signals projections without publishing a legacy broadcast. State
// owners call it after committing the change, including for private scopes.
func (b *Bus) MarkDirty(kind, key string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.markDirty(kind, key)
}

func (b *Bus) markDirty(kind, key string) {
	for s := range b.dirty {
		if s.overflow {
			continue
		}
		key, relevant := s.match(kind, key)
		if !relevant {
			continue
		}
		if s.keys == nil {
			s.keys = make(map[string]struct{})
		}
		s.keys[key] = struct{}{}
		if len(s.keys) > dirtyKeyLimit {
			s.keys, s.overflow = nil, true
		}
		s.signal()
	}
}
