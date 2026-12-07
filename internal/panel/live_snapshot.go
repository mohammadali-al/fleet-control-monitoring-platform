package panel

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/fleet"
)

const (
	livePageItems = 128
	livePageBytes = 512 << 10
	liveCutLimit  = 16
	liveCutBytes  = 32 << 20
	liveCutTTL    = 20 * time.Second
)

func newLiveRegistry(bus func() *fleet.Bus) *liveRegistry {
	return &liveRegistry{
		bus: bus, streams: make(map[string]liveStream),
		scopes: make(map[liveKey]*liveProjection), cuts: make(map[string]liveCut),
	}
}

type liveCut struct {
	key      liveKey
	session  string
	expires  time.Time
	size     int
	snapshot liveSnapshot
}

type liveSnapshot struct {
	Epoch    string          `json:"epoch"`
	Revision uint64          `json:"revision"`
	Items    []liveItem      `json:"items"`
	Meta     json.RawMessage `json:"meta,omitempty"`
	Cursor   string          `json:"cursor,omitempty"`
	After    string          `json:"after,omitempty"`
	Page     string          `json:"page,omitempty"`
	Next     int             `json:"next,omitempty"`
}

func (s *server) liveSnapshot(w http.ResponseWriter, r *http.Request) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || len(r.URL.RawQuery) > 2048 {
		writeLiveError(w, 400, "invalid_query")
		return
	}
	for key, values := range q {
		if len(values) != 1 || (key != "scope" && key != "page" && key != "offset" && key != "after") {
			writeLiveError(w, 400, "invalid_query")
			return
		}
	}
	reg := s.streams
	source, key, status := reg.resolve(r, r.PathValue("stream"), q.Get("scope"))
	if status != http.StatusOK {
		writeLiveError(w, status, "scope_unavailable")
		return
	}
	session := liveSession(r)
	w.Header().Set("X-Live-Session", session)
	page, after := q.Get("page"), q.Get("after")
	if page != "" {
		offset, err := strconv.Atoi(q.Get("offset"))
		if err != nil || offset <= 0 || q.Has("after") || !liveToken(page, 32) {
			writeLiveError(w, 400, "invalid_page")
			return
		}
		cut, ok := reg.getCut(page, key, session)
		if !ok {
			writeLiveError(w, http.StatusConflict, "snapshot_expired")
			return
		}
		if offset >= len(cut.Items) {
			writeLiveError(w, 400, "invalid_page")
			return
		}
		w.Header().Set("ETag", cut.etag())
		writeJSON(w, http.StatusOK, cut.page(page, offset))
		return
	}
	if q.Has("page") || q.Has("offset") || (q.Has("after") && (after == "" || len(after) > 160 || source.appendRead == nil)) {
		writeLiveError(w, 400, "invalid_query")
		return
	}
	p, release, err := reg.acquire(source, key)
	if err != nil {
		writeLiveError(w, 503, "stream_busy")
		return
	}
	defer release()
	cut, unchanged, err := p.snapshot(r.Header.Get("If-None-Match"), after)
	switch {
	case errors.Is(err, errLiveHistory):
		writeLiveError(w, http.StatusGone, "history_expired")
		return
	case err != nil:
		writeLiveError(w, 503, "source_unavailable")
		return
	}
	w.Header().Set("ETag", cut.etag())
	if unchanged {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	first := cut.page("", 0)
	if first.Next != 0 {
		var id string
		var stored liveSnapshot
		id, stored, err = reg.putCut(key, session, cut)
		if err != nil {
			w.Header().Del("ETag")
			writeLiveError(w, 503, "stream_busy")
			return
		}
		first = stored.page(id, 0)
	}
	writeJSON(w, http.StatusOK, first)
}

func writeLiveError(w http.ResponseWriter, status int, reason string) {
	writeJSON(w, status, errBody(reason))
}

func (p *liveProjection) snapshot(match, after string) (liveSnapshot, bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.sync(); err != nil {
		return liveSnapshot{}, false, err
	}
	snap := liveSnapshot{Epoch: p.epoch, Revision: p.revision, Meta: p.meta, Cursor: p.cursor, After: after}
	// A range request must prove coverage even if the caller sent the
	// current ETag. An after cursor at this cut's head has no missing range.
	if (after == "" || after == p.cursor) && matchesLiveETag(match, snap.etag()) {
		return snap, true, nil
	}
	snap.Items = make([]liveItem, 0)
	if p.source.appendRead == nil {
		for _, row := range p.rows {
			snap.Items = append(snap.Items, row)
		}
		sort.Slice(snap.Items, func(i, j int) bool { return snap.Items[i].Key < snap.Items[j].Key })
	} else if after == "" || after == p.floorCursor {
		snap.Items = append(snap.Items, p.records...)
	} else if after != p.cursor {
		for i, item := range p.records {
			if item.Key == after {
				snap.Items = append(snap.Items, p.records[i+1:]...)
				return snap, false, nil
			}
		}
		if p.source.appendRange == nil {
			return liveSnapshot{}, false, errLiveHistory
		}
		items, err := p.source.appendRange(p.key.scope, after, p.cursor)
		if err != nil {
			return liveSnapshot{}, false, err
		}
		if len(items) == 0 || items[len(items)-1].Key != p.cursor {
			return liveSnapshot{}, false, errLiveHistory
		}
		if err := validateLiveItems(items); err != nil {
			return liveSnapshot{}, false, err
		}
		snap.Items = items
	}
	return snap, false, nil
}

func (s liveSnapshot) etag() string {
	return fmt.Sprintf("\"%s-%d\"", s.Epoch, s.Revision)
}

func matchesLiveETag(header, etag string) bool {
	for _, value := range strings.Split(header, ",") {
		value = strings.TrimSpace(value)
		if value == "*" || strings.TrimPrefix(value, "W/") == etag {
			return true
		}
	}
	return false
}

func (s liveSnapshot) page(token string, start int) liveSnapshot {
	end := start
	size := len(s.Meta) + 1024
	for end < len(s.Items) && end-start < livePageItems {
		size += s.Items[end].size()
		if size > livePageBytes {
			break
		}
		end++
	}
	page := s
	page.Items = s.Items[start:end]
	if end < len(s.Items) {
		page.Page, page.Next = token, end
	}
	return page
}

// putCut stores snap for paged retrieval and returns its page token together
// with the snapshot now bound to that token. On a dedup hit it returns the
// already-stored snapshot, not snap, so the caller serves page 1 from the same
// coherent cut that later pages come from (a fresh page 1 spliced onto cached
// later pages would otherwise mix inconsistent coverage).
func (h *liveRegistry) putCut(key liveKey, session string, snap liveSnapshot) (string, liveSnapshot, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := time.Now()
	size := len(snap.Meta)
	for _, item := range snap.Items {
		size += item.size()
	}
	total := size
	for id, cut := range h.cuts {
		if !now.Before(cut.expires) {
			delete(h.cuts, id)
		} else if cut.key == key && cut.session == session && cut.snapshot.Epoch == snap.Epoch &&
			cut.snapshot.Revision == snap.Revision && cut.snapshot.After == snap.After {
			return id, cut.snapshot, nil
		} else {
			total += cut.size
		}
	}
	if len(h.cuts) >= liveCutLimit || total > liveCutBytes {
		return "", liveSnapshot{}, errLiveLimit
	}
	id := liveID()
	h.cuts[id] = liveCut{
		key: key, session: session, snapshot: snap, size: size, expires: now.Add(liveCutTTL),
	}
	return id, snap, nil
}

func (h *liveRegistry) getCut(id string, key liveKey, session string) (liveSnapshot, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	cut, ok := h.cuts[id]
	if ok && !time.Now().Before(cut.expires) {
		delete(h.cuts, id)
		ok = false
	}
	return cut.snapshot, ok && cut.key == key && cut.session == session
}
