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
	Now         time.Time         `json:"now"`
	ServerNow   *time.Time        `json:"server_now,omitempty"`
	From        *time.Time        `json:"from,omitempty"`
	To          *time.Time        `json:"to,omitempty"`
	CoveredFrom *time.Time        `json:"covered_from,omitempty"`
	Started     *time.Time        `json:"started,omitempty"`
	Points      []fleet.LivePoint `json:"points"`
	Incomplete  bool              `json:"incomplete,omitempty"`
	// Unverified marks a cut whose missing span is only beyond this in-memory
	// Series (e.g. before it started, with a durable store present): the live
	// owner cannot answer for it, but nothing proves readings were lost. It is
	// distinct from a confirmed loss (capacity/retention), which does warn.
	Unverified bool   `json:"unverified,omitempty"`
	Loss       string `json:"loss,omitempty"`
}

type monitorSampleCoverage struct {
	serverNow   time.Time
	from        time.Time
	to          time.Time
	coveredFrom *time.Time
	started     time.Time
	incomplete  bool
	unverified  bool
	loss        string
}

// Each piece fits an item. T-0133 publishes the whole cut in one patch or
// issues snapshot_required when that patch exceeds its frame budget. The
// same cursor is the final item of the paged recovery response.
func monitorSampleItems(c monitorCursor, cov monitorSampleCoverage, cut fleet.SeriesCut) ([]liveItem, error) {
	items := make([]liveItem, 0)
	piece := monitorSamplePiece{
		Now:        c.at,
		Points:     []fleet.LivePoint{},
		Incomplete: cov.incomplete || cut.Incomplete,
		Unverified: cov.unverified && !cut.Incomplete,
		Loss:       cov.loss,
	}
	if !cov.serverNow.IsZero() {
		t := cov.serverNow
		piece.ServerNow = &t
	}
	if !cov.started.IsZero() {
		t := cov.started
		piece.Started = &t
	}
	if !cov.from.IsZero() {
		t := cov.from
		piece.From = &t
	}
	if !cov.to.IsZero() {
		t := cov.to
		piece.To = &t
	}
	if !piece.Incomplete && cov.coveredFrom != nil {
		t := *cov.coveredFrom
		piece.CoveredFrom = &t
	} else if cov.incomplete && !cut.Incomplete && cov.coveredFrom != nil {
		t := *cov.coveredFrom
		piece.CoveredFrom = &t
	}
	if cut.Incomplete && piece.Loss == "" {
		piece.Loss = "capacity"
	}

	type encodedArrival struct {
		point  fleet.LivePoint
		cursor uint64
		raw    []byte
	}
	encoded := make([]encodedArrival, 0, len(cut.Arrivals))
	for _, row := range cut.Arrivals {
		b, err := json.Marshal(row.LivePoint)
		if err != nil {
			return nil, err
		}
		if len(b)+512 > monitorChunkBytes {
			piece.Incomplete = true
			piece.Unverified = false
			piece.CoveredFrom = nil
			if piece.Loss == "" {
				piece.Loss = "oversized_point"
			}
			continue
		}
		encoded = append(encoded, encodedArrival{point: row.LivePoint, cursor: row.Cursor, raw: b})
	}
	baseRaw, err := json.Marshal(piece)
	if err != nil {
		return nil, err
	}
	baseSize := len(baseRaw) + 2
	size := baseSize
	var last uint64
	flush := func(seq uint64) error {
		raw, err := json.Marshal(piece)
		if err != nil {
			return err
		}
		items = append(items, liveItem{Key: (monitorCursor{c.epoch, seq, c.at}).String(), Value: raw})
		piece.Points = nil
		size = baseSize
		return nil
	}
	for _, row := range encoded {
		if len(piece.Points) != 0 && size+len(row.raw)+1 > monitorChunkBytes {
			if err := flush(last); err != nil {
				return nil, err
			}
		}
		piece.Points = append(piece.Points, row.point)
		last = row.cursor
		size += len(row.raw) + 1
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
					from := cursor.at
					if from.After(cut.Now) {
						from = cut.Now
					}
					cov := monitorSampleCoverage{serverNow: cut.Now, from: from, to: cut.Now, coveredFrom: &from, started: cut.Started}
					items, err := monitorSampleItems(monitorCursor{cut.Epoch, cut.Cursor, cut.Now}, cov, cut)
					return items, false, err
				}
			}
			from := now.Add(-defaultWindowSec * time.Second)
			cut := o.Series.ReadLive("", nil, nil, from, time.Time{})
			published = now
			cov := monitorSampleBandCoverage(o, from, cut.Now, cut)
			items, err := monitorSampleItems(monitorCursor{cut.Epoch, cut.Cursor, cut.Now}, cov, cut)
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
			covFrom := from.at
			if covFrom.After(to.at) {
				covFrom = to.at
			}
			cov := monitorSampleCoverage{serverNow: cut.Now, from: covFrom, to: to.at, coveredFrom: &covFrom, started: cut.Started}
			return monitorSampleItems(to, cov, cut)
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
		var id string
		var stored liveSnapshot
		id, stored, err = reg.putCut(key, session, snap)
		if err != nil {
			w.Header().Del("ETag")
			writeLiveError(w, 503, "stream_busy")
			return
		}
		first = stored.page(id, 0)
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
	from, toArg := c.at.Add(-defaultWindowSec*time.Second), time.Time{}
	reqTo := c.at
	if older {
		toArg = from
		reqTo = from
		from = c.at.Add(-maxWindowSec * time.Second)
	}
	cut := o.Series.ReadLive(c.epoch, nil, &c.seq, from, toArg)
	if cut.Epoch != c.epoch || c.at.After(cut.Now) || cut.Now.Sub(c.at) >= fleet.DefaultSeriesRetention {
		return nil, errLiveHistory
	}
	retentionFrom := cut.Now.Add(-fleet.DefaultSeriesRetention)
	if older && !reqTo.After(retentionFrom) {
		return nil, errLiveHistory
	}
	if c.seq > 0 && cut.Incomplete && len(cut.Arrivals) == 0 {
		head := o.Series.ReadLive(c.epoch, nil, nil, cut.Now.Add(24*time.Hour), time.Time{})
		if head.Epoch != c.epoch || c.seq > head.Cursor {
			return nil, errLiveHistory
		}
	}
	cov := monitorSampleBandCoverage(o, from, reqTo, cut)
	return monitorSampleItems(c, cov, cut)
}

func monitorSampleBandCoverage(o *fleet.Observe, from, to time.Time, cut fleet.SeriesCut) monitorSampleCoverage {
	retentionFrom := cut.Now.Add(-fleet.DefaultSeriesRetention)
	hasCapacityDrop := cut.Incomplete
	// Historical metrics do not carry the ingest cursor (or exact point
	// identity), so they cannot fill a cut from before this Series started.
	hasStoreGap := o.Store != nil && from.Before(cut.Started)
	hasRetentionGap := from.Before(retentionFrom) && (o.Store != nil || cut.Started.Before(retentionFrom))
	cov := monitorSampleCoverage{
		serverNow: cut.Now,
		from:      from,
		to:        to,
		started:   cut.Started,
	}
	switch {
	case hasCapacityDrop:
		cov.incomplete = true
		cov.loss = "capacity"
	case hasStoreGap || hasRetentionGap:
		cov.incomplete = true
		cf := from
		if hasRetentionGap && cf.Before(retentionFrom) {
			cf = retentionFrom
		}
		if hasStoreGap && cf.Before(cut.Started) {
			cf = cut.Started
		}
		if cf.After(to) {
			cf = to
		}
		cov.coveredFrom = &cf
		if hasStoreGap && (!hasRetentionGap || cut.Started.After(retentionFrom)) {
			// The only missing span is before this in-memory Series started and
			// a durable store may still hold it: unverified, not a confirmed
			// loss, so it must not raise the persistent older-readings warning.
			cov.loss = "before_series_start"
			cov.unverified = true
		} else {
			cov.loss = "retention"
		}
	default:
		cf := from
		cov.coveredFrom = &cf
	}
	return cov
}
