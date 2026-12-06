package fleet

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"sort"
	"sync"
	"time"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/monitor"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/probe"
)

// Series keeps the most recent probe results in memory for the panel's live
// charts and fans new ones out to subscribers. It is a monitor.Sink (the
// ingest path writes into it). It is not the long-term store: that is a
// time-series database behind the same Sink interface, later.
type Series struct {
	retention time.Duration
	maxPoints int
	now       func() time.Time

	mu     sync.Mutex
	byKey  map[string]*seriesBuf
	subs   map[int]*feedSub
	nextID int

	epoch   string
	cursor  uint64
	journal []SeriesArrival
	head    int
	bytes   int
	onWrite func()
	started time.Time
	swept   time.Time
	cutOff  time.Time // latest capture time of a point dropped under capacity pressure
}

// Retention and size bounds of a Series.
const (
	DefaultSeriesRetention = 10 * time.Minute
	maxSeriesPoints        = 4000 // per (agent, target); 10 min at the fastest 300 ms rate is 2000
	maxSeriesKeys          = 2048
	maxSeriesArrivals      = 64000
	maxSeriesArrivalBytes  = 12 << 20 // conservative upper bound for encoded live points
)

// Point is one probe result as the panel shows it.
type Point struct {
	ID     string    `json:"id,omitempty"`
	T      time.Time `json:"t"`
	Ms     float64   `json:"ms"` // response time in milliseconds (0 for a failed probe)
	OK     bool      `json:"ok"`
	Status int       `json:"status,omitempty"`
	Error  string    `json:"error,omitempty"`
	Loss   float64   `json:"loss,omitempty"`
}

// SeriesKey identifies one line: a probe target on one monitor agent.
type SeriesKey struct {
	Agent      string     `json:"agent"`
	Target     string     `json:"target"`
	HistoryKey string     `json:"history_key,omitempty"`
	Type       probe.Type `json:"type"`
}

// SeriesData is one line with its points, oldest first.
type SeriesData struct {
	SeriesKey
	Points []Point `json:"points"`
}

// LivePoint is one new result on the live feed.
type LivePoint struct {
	SeriesKey
	Point
}

type seriesBuf struct {
	key SeriesKey
	at  time.Time
}

// SeriesArrival is a point in ingestion order, independent of capture time.
type SeriesArrival struct {
	Cursor uint64
	LivePoint
	at   time.Time
	size int
}

// SeriesCut describes the live owner's retained data at one ingestion cursor.
type SeriesCut struct {
	Epoch      string
	Now        time.Time
	Started    time.Time
	Cursor     uint64
	Arrivals   []SeriesArrival
	Incomplete bool
}

type feedSub struct {
	ch chan []LivePoint
}

// NewSeries returns an empty Series keeping retention of history (default
// DefaultSeriesRetention).
func NewSeries(retention time.Duration) *Series {
	if retention <= 0 {
		retention = DefaultSeriesRetention
	}
	var epoch [16]byte
	if _, err := rand.Read(epoch[:]); err != nil {
		panic(err)
	}
	return &Series{retention: retention, maxPoints: maxSeriesPoints, now: time.Now, epoch: hex.EncodeToString(epoch[:]),
		byKey: map[string]*seriesBuf{}, subs: map[int]*feedSub{}, started: time.Now()}
}

// OnWrite installs the manager's live-state invalidation callback.
func (s *Series) OnWrite(notify func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onWrite = notify
}

// Write implements monitor.Sink.
func (s *Series) Write(_ context.Context, samples []monitor.Sample) error {
	if len(samples) == 0 {
		return nil
	}
	live := make([]LivePoint, 0, len(samples))
	s.mu.Lock()
	now := s.now()
	cut := now.Add(-s.retention)
	if now.Sub(s.swept) >= time.Second {
		for id, b := range s.byKey {
			if b.at.Before(cut) {
				delete(s.byKey, id)
			}
		}
		s.swept = now
	}
	for _, sm := range samples {
		r := sm.Result
		t := r.Time
		if t.IsZero() {
			t = now
		}
		s.cursor++
		p := Point{ID: monitor.PointIdentity(sm, t, s.epoch, s.cursor), T: t, OK: r.OK, Status: r.Status, Error: r.Error, Loss: r.Loss}
		if r.OK {
			p.Ms = float64(r.Latency) / float64(time.Millisecond)
		}
		key := SeriesKey{Agent: sm.Agent, Target: r.TargetID, HistoryKey: sm.HistoryKey, Type: r.Type}
		id := key.Agent + "\x00" + key.Target
		b := s.byKey[id]
		if b == nil {
			if len(s.byKey) >= maxSeriesKeys {
				s.evictSeries()
			}
			b = &seriesBuf{key: key}
			s.byKey[id] = b
		}
		b.at = now
		if key.HistoryKey != "" {
			b.key.HistoryKey = key.HistoryKey
		}
		lp := LivePoint{SeriesKey: b.key, Point: p}
		live = append(live, lp)
		size := 256 + len(lp.ID) + 6*(len(lp.Agent)+len(lp.Target)+len(lp.HistoryKey)+len(lp.Type)+len(lp.Error))
		s.journal = append(s.journal, SeriesArrival{Cursor: s.cursor, LivePoint: lp, at: now, size: size})
		s.bytes += size
	}
	s.trimArrivals(now)
	for _, sub := range s.subs {
		select {
		case sub.ch <- live:
		default: // a slow browser misses points; the next snapshot catches up
		}
	}
	notify := s.onWrite
	s.mu.Unlock()
	if notify != nil {
		notify()
	}
	return nil
}

// Snapshot returns every series with the points newer than since, ordered by
// agent then target. Series with no points in the range are omitted.
func (s *Series) Snapshot(since time.Time) []SeriesData {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	s.trimArrivals(now)
	since = maxTime(since, now.Add(-s.retention))
	groups := make(map[string]*SeriesData)
	for _, row := range s.journal[s.head:] {
		if row.T.Before(since) {
			continue
		}
		key := row.Agent + "\x00" + row.Target
		series := groups[key]
		if series == nil {
			series = &SeriesData{SeriesKey: row.SeriesKey}
			if b := s.byKey[key]; b != nil {
				series.SeriesKey = b.key
			}
			groups[key] = series
		}
		series.Points = append(series.Points, row.Point)
	}
	out := make([]SeriesData, 0, len(groups))
	for _, series := range groups {
		if n := len(series.Points) - s.maxPoints; n > 0 {
			series.Points = series.Points[n:]
		}
		sort.SliceStable(series.Points, func(i, j int) bool { return series.Points[i].T.Before(series.Points[j].T) })
		out = append(out, *series)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Agent != out[j].Agent {
			return out[i].Agent < out[j].Agent
		}
		return out[i].Target < out[j].Target
	})
	return out
}

func maxTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return b
	}
	return a
}

func (s *Series) evictSeries() {
	var key string
	var oldest time.Time
	for id, b := range s.byKey {
		if oldest.IsZero() || b.at.Before(oldest) {
			key, oldest = id, b.at
		}
	}
	delete(s.byKey, key)
}

func (s *Series) trimArrivals(now time.Time) {
	for s.head < len(s.journal) {
		item := s.journal[s.head]
		over := len(s.journal)-s.head > maxSeriesArrivals || s.bytes > maxSeriesArrivalBytes
		if !over && now.Sub(item.at) <= s.retention {
			break
		}
		if over {
			s.cutOff = maxTime(s.cutOff, item.T)
		}
		s.bytes -= item.size
		s.journal[s.head] = SeriesArrival{}
		s.head++
	}
	if s.head >= 512 && s.head*2 >= len(s.journal) {
		s.journal = append([]SeriesArrival(nil), s.journal[s.head:]...)
		s.head = 0
	}
}

// ReadLive returns one atomic cut. A cursor query intentionally ignores
// capture times, so a newly arrived old result cannot be lost in recovery.
// A band query uses [from,to) and may be restricted to a previously seen cut.
func (s *Series) ReadLive(epoch string, after, through *uint64, from, to time.Time) SeriesCut {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	s.trimArrivals(now)
	out := SeriesCut{Epoch: s.epoch, Now: now, Started: s.started, Cursor: s.cursor}
	if through != nil {
		out.Cursor = *through
	}
	if (epoch != "" && epoch != s.epoch) || out.Cursor > s.cursor {
		out.Incomplete = true
		return out
	}
	items := s.journal[s.head:]
	if after != nil {
		floor := s.cursor
		if len(items) != 0 {
			floor = items[0].Cursor - 1
		}
		if *after < floor || *after > out.Cursor {
			out.Incomplete = true
			return out
		}
		items = items[len(items)-int(s.cursor-*after):]
	} else {
		from = maxTime(from, now.Add(-s.retention))
		out.Incomplete = !s.cutOff.Before(from)
	}
	for _, item := range items {
		if item.Cursor > out.Cursor {
			break
		}
		if after != nil || (!item.T.Before(from) && (to.IsZero() || item.T.Before(to))) {
			out.Arrivals = append(out.Arrivals, item)
		}
	}
	return out
}

// Subscribe returns a channel of new results (batches as they were ingested)
// and a cancel func. A subscriber that cannot keep up misses batches.
func (s *Series) Subscribe() (<-chan []LivePoint, func()) {
	sub := &feedSub{ch: make(chan []LivePoint, 64)}
	s.mu.Lock()
	id := s.nextID
	s.nextID++
	s.subs[id] = sub
	s.mu.Unlock()
	var once sync.Once
	return sub.ch, func() {
		once.Do(func() {
			s.mu.Lock()
			delete(s.subs, id)
			s.mu.Unlock()
		})
	}
}
