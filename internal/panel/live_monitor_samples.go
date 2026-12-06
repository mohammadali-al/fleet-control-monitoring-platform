package panel

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/fleet"
)

const (
	monitorSamples     = "monitor.samples"
	monitorBatchPeriod = time.Second
	monitorIdlePeriod  = 5 * time.Second
	monitorChunkBytes  = 96 << 10
)

func init() { registerLiveStream(monitorSampleStream) }

func monitorObserve(s *server) *fleet.Observe {
	if ob, ok := s.be.(observer); ok {
		return ob.Observe()
	}
	return nil
}

type monitorCursor struct {
	epoch string
	seq   uint64
	at    time.Time
}

func (c monitorCursor) String() string {
	return fmt.Sprintf("%s-%d-%d", c.epoch, c.seq, c.at.UnixNano())
}

func parseMonitorCursor(key string) (monitorCursor, bool) {
	parts := strings.Split(key, "-")
	if len(parts) != 3 || len(parts[0]) != 32 || !liveToken(parts[0], 32) {
		return monitorCursor{}, false
	}
	n, e := strconv.ParseUint(parts[1], 10, 64)
	ts, e2 := strconv.ParseInt(parts[2], 10, 64)
	return monitorCursor{parts[0], n, time.Unix(0, ts).UTC()}, e == nil && e2 == nil && ts > 0
}

type monitorSamplePiece struct {
	Now        time.Time         `json:"now"`
	Points     []fleet.LivePoint `json:"points"`
	Incomplete bool              `json:"incomplete,omitempty"`
}

// Each piece fits an item. T-0133 publishes the whole cut in one patch or
// issues snapshot_required when that patch exceeds its frame budget. The
// same cursor is the final item of the paged recovery response.
func monitorSampleItems(c monitorCursor, cut fleet.SeriesCut) ([]liveItem, error) {
	items := make([]liveItem, 0)
	piece := monitorSamplePiece{Now: c.at, Points: []fleet.LivePoint{}, Incomplete: cut.Incomplete}
	size := 256
	var last uint64
	flush := func(seq uint64) error {
		raw, err := json.Marshal(piece)
		if err != nil {
			return err
		}
		items = append(items, liveItem{Key: (monitorCursor{c.epoch, seq, c.at}).String(), Value: raw})
		piece.Points = nil
		size = 256
		return nil
	}
	for _, row := range cut.Arrivals {
		b, err := json.Marshal(row.LivePoint)
		if err != nil {
			return nil, err
		}
		if len(b)+256 > monitorChunkBytes {
			piece.Incomplete = true
			continue
		}
		if len(piece.Points) != 0 && size+len(b)+1 > monitorChunkBytes {
			if err := flush(last); err != nil {
				return nil, err
			}
		}
		piece.Points = append(piece.Points, row.LivePoint)
		last = row.Cursor
		size += len(b) + 1
	}
	if err := flush(c.seq); err != nil {
		return nil, err
	}
	return items, validateLiveItems(items)
}

func monitorSampleStream(s *server) liveStream {
	// This stream has one aggregate scope. Its read hook is serialized under
	// the shared projection lock. The timer restores a dirty wake consumed
	// during the rate limit, including one consumed by an HTTP snapshot.
	var published time.Time
	var pending *time.Timer
	return liveStream{
		name: monitorSamples,
		dirty: func(_, kind, _ string) (string, bool) {
			return monitorSamples, kind == fleet.EventMonitorSamples
		},
		appendRead: func(_, after string) ([]liveItem, bool, error) {
			o := monitorObserve(s)
			if o == nil || o.Series == nil {
				return nil, false, fleet.ErrUnavailable
			}
			now := time.Now().UTC()
			cursor, haveCursor := parseMonitorCursor(after)
			if haveCursor {
				if wait := monitorBatchPeriod - now.Sub(published); wait > 0 {
					if pending == nil {
						pending = time.AfterFunc(wait, func() { s.be.Bus().MarkDirty(fleet.EventMonitorSamples, "") })
					}
					return nil, false, nil
				}
				pending = nil
				cut := o.Series.ReadLive(cursor.epoch, &cursor.seq, nil, time.Time{}, time.Time{})
				if !cut.Incomplete {
					if cut.Cursor == cursor.seq && now.Sub(cursor.at) < monitorIdlePeriod {
						return nil, false, nil
					}
					published = now
					items, err := monitorSampleItems(monitorCursor{cut.Epoch, cut.Cursor, cut.Now}, cut)
					return items, false, err
				}
			}
			cut := o.Series.ReadLive("", nil, nil, now.Add(-defaultWindowSec*time.Second), time.Time{})
			published = now
			items, err := monitorSampleItems(monitorCursor{cut.Epoch, cut.Cursor, cut.Now}, cut)
			return items, haveCursor, err
		},
		appendRange: func(_, after, through string) ([]liveItem, error) {
			from, ok := parseMonitorCursor(after)
			to, ok2 := parseMonitorCursor(through)
			o := monitorObserve(s)
			if !ok || !ok2 || from.epoch != to.epoch || o == nil || o.Series == nil {
				return nil, errLiveHistory
			}
			cut := o.Series.ReadLive(from.epoch, &from.seq, &to.seq, time.Time{}, time.Time{})
			if cut.Incomplete {
				return nil, errLiveHistory
			}
			return monitorSampleItems(to, cut)
		},
	}
}

// monitorSampleSnapshot uses the shared cuts, pagination, epoch, revision and
// cursor recovery. A new reader starts with a 60-second view even if the
// aggregate projection has accumulated a longer replay tail. The older band
// is tied to that reader's initial cursor and can be merged during delivery.
func (s *server) monitorSampleSnapshot(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	scope := q.Get("scope")
	older := strings.HasPrefix(scope, "older:")
	if s.streams.streams[monitorSamples].appendRead == nil || (!older && r.URL.RawQuery != "") {
		r.SetPathValue("stream", monitorSamples)
		s.liveSnapshot(w, r)
		return
	}
	reg := s.streams
	source, key, status := reg.resolve(r, monitorSamples, "")
	if status != http.StatusOK {
		writeLiveError(w, status, "scope_unavailable")
		return
	}
	session := liveSession(r)
	w.Header().Set("X-Live-Session", session)
	var snap liveSnapshot
	var err error
	if older {
		q, err = parseMonitorBandQuery(r)
		if err != nil {
			writeLiveError(w, 400, "invalid_query")
			return
		}
		cursor, ok := parseMonitorCursor(strings.TrimPrefix(scope, "older:"))
		if !ok {
			writeLiveError(w, 400, "invalid_scope")
			return
		}
		key.scope = scope
		if page := q.Get("page"); page != "" {
			cut, found := reg.getCut(page, key, session)
			if !found {
				writeLiveError(w, 409, "snapshot_expired")
				return
			}
			offset, err := strconv.Atoi(q.Get("offset"))
			if err != nil || offset <= 0 || offset >= len(cut.Items) {
				writeLiveError(w, 400, "invalid_page")
				return
			}
			w.Header().Set("ETag", cut.etag())
			writeJSON(w, 200, cut.page(page, offset))
			return
		}
		snap = liveSnapshot{Cursor: cursor.String(), Epoch: cursor.epoch}
		snap.Items, err = s.monitorSampleBand(cursor, true)
	} else {
		p, release, acquireErr := reg.acquire(source, key)
		if acquireErr != nil {
			writeLiveError(w, 503, "stream_busy")
			return
		}
		defer release()
		var unchanged bool
		snap, unchanged, err = p.snapshot(r.Header.Get("If-None-Match"), "")
		if err == nil && unchanged {
			w.Header().Set("ETag", snap.etag())
			w.WriteHeader(304)
			return
		}
		if err == nil {
			cursor, ok := parseMonitorCursor(snap.Cursor)
			if !ok {
				writeLiveError(w, 503, "source_unavailable")
				return
			}
			snap.Items, err = s.monitorSampleBand(cursor, false)
		}
	}
	if errors.Is(err, errLiveHistory) {
		writeLiveError(w, 410, "history_expired")
		return
	}
	if err != nil {
		writeLiveError(w, 503, "source_unavailable")
		return
	}
	w.Header().Set("ETag", snap.etag())
	first := snap.page("", 0)
	if first.Next != 0 {
		first.Page, err = reg.putCut(key, session, snap)
		if err != nil {
			w.Header().Del("ETag")
			writeLiveError(w, 503, "stream_busy")
			return
		}
	}
	writeJSON(w, 200, first)
}

func parseMonitorBandQuery(r *http.Request) (url.Values, error) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, err
	}
	for key, values := range q {
		if len(values) != 1 || (key != "scope" && key != "page" && key != "offset") {
			return nil, errors.New("invalid monitor band query")
		}
	}
	if len(r.URL.RawQuery) > 2048 || q.Has("offset") != q.Has("page") || (q.Has("page") && !liveToken(q.Get("page"), 32)) {
		return nil, errors.New("invalid monitor band page")
	}
	return q, nil
}

func (s *server) monitorSampleBand(c monitorCursor, older bool) ([]liveItem, error) {
	o := monitorObserve(s)
	if o == nil || o.Series == nil {
		return nil, fleet.ErrUnavailable
	}
	from, to := c.at.Add(-defaultWindowSec*time.Second), time.Time{}
	if older {
		to, from = from, c.at.Add(-maxWindowSec*time.Second)
	}
	cut := o.Series.ReadLive(c.epoch, nil, &c.seq, from, to)
	if cut.Epoch != c.epoch || c.at.After(cut.Now) || cut.Now.Sub(c.at) >= fleet.DefaultSeriesRetention {
		return nil, errLiveHistory
	}
	// Historical metrics do not carry the ingest cursor (or exact point
	// identity), so they cannot fill a cut from before this Series started.
	if o.Store != nil && from.Before(cut.Started) {
		cut.Incomplete = true
	}
	return monitorSampleItems(c, cut)
}
