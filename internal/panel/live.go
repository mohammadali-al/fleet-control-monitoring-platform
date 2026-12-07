package panel

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/fleet"
)

const (
	liveVersion       = 1
	liveMaxScopes     = 32
	liveMaxItems      = 8192
	liveMaxStateBytes = 16 << 20
	liveMaxValueBytes = 128 << 10
	liveMaxFrameBytes = 256 << 10
	liveReplayFrames  = 64
	liveReplayBytes   = 1 << 20
	liveAppendTail    = 1024
	liveCoalesce      = 40 * time.Millisecond
	liveReconcile     = 15 * time.Second
	liveScopeTTL      = 2 * time.Minute
)

var (
	errLiveLimit   = errors.New("live stream capacity exceeded")
	errLiveHistory = errors.New("append history expired")
)

// liveStream is registered during panel construction by the stream owner.
// normalize returns its canonical scope. Scoped streams must supply authorize
// and use the same access check for their ordinary operator endpoint. dirty
// only matches keys and must not read owner state under the Bus lock.
type liveStream struct {
	name      string
	normalize func(string) (string, error)
	authorize func(*http.Request, string) error
	dirty     func(scope, kind, key string) (string, bool)
	// load receives nil for a full read. A missing requested key is a
	// deletion. Returned values must be detached from mutable owner state.
	load     func(scope string, keys []string) (map[string]any, error)
	metadata func(rows map[string]liveItem) (any, error)
	// Append sources read ordered records after an owner cursor (the last
	// record key). An empty cursor requests the retained baseline. When a
	// cursor is irreparable, return the retained baseline with expired set.
	appendRead func(scope, after string) (items []liveItem, expired bool, err error)
	// Optional durable range read through the given inclusive cursor. Give
	// errLiveHistory if unavailable. The HTTP limits also apply to this cut.
	appendRange func(scope, after, through string) ([]liveItem, error)
}

func (s liveStream) kind() string {
	if s.appendRead != nil {
		return "append"
	}
	return "latest"
}

type liveItem struct {
	Key   string          `json:"key"`
	Value json.RawMessage `json:"value"`
	model any
}

func (r liveItem) size() int { return len(r.Key)*6 + len(r.Value) + 32 }

type liveDelta struct {
	Base     uint64          `json:"base_revision"`
	Revision uint64          `json:"revision"`
	Upserts  []liveItem      `json:"upserts,omitempty"`
	Removals []string        `json:"removals,omitempty"`
	Append   []liveItem      `json:"append,omitempty"`
	Meta     json.RawMessage `json:"meta,omitempty"`
	Cursor   string          `json:"cursor,omitempty"`
	size     int
}

type liveKey struct{ stream, scope, operator string }

type liveRegistry struct {
	bus     func() *fleet.Bus
	streams map[string]liveStream

	mu     sync.Mutex
	scopes map[liveKey]*liveProjection
	cuts   map[string]liveCut
}

// registerLiveStream is called during package initialization by source files.
// Each panel instance builds its own projection registry from these factories.
var liveStreamFactories []func(*server) liveStream

func registerLiveStream(build func(*server) liveStream) {
	liveStreamFactories = append(liveStreamFactories, build)
}

func (h *liveRegistry) register(source liveStream) {
	if !liveStreamName(source.name) || (source.load == nil) == (source.appendRead == nil) ||
		(source.normalize != nil && source.authorize == nil) || h.streams[source.name].name != "" {
		panic("invalid live stream registration")
	}
	h.streams[source.name] = source
}

func (h *liveRegistry) resolve(r *http.Request, stream, scope string) (liveStream, liveKey, int) {
	source, ok := h.streams[stream]
	if !ok {
		return source, liveKey{}, http.StatusNotFound
	}
	if len(scope) > 160 || (scope != "" && source.normalize == nil) {
		return source, liveKey{}, http.StatusBadRequest
	}
	if source.normalize != nil {
		s, err := source.normalize(scope)
		if err != nil || len(s) > 160 {
			return source, liveKey{}, http.StatusBadRequest
		}
		scope = s
	}
	key := liveKey{stream: stream, scope: scope}
	if source.authorize != nil {
		if err := source.authorize(r, scope); err != nil {
			return source, liveKey{}, statusFor(err)
		}
		key.operator = operatorFrom(r)
	}
	return source, key, http.StatusOK
}

func (h *liveRegistry) acquire(source liveStream, key liveKey) (*liveProjection, func(), error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := time.Now()
	var oldest *liveProjection
	for _, p := range h.scopes {
		if p.refs != 0 {
			continue
		}
		if now.Sub(p.lastUse) >= liveScopeTTL {
			h.evict(p)
		} else if oldest == nil || p.lastUse.Before(oldest.lastUse) {
			oldest = p
		}
	}
	p := h.scopes[key]
	if p == nil {
		if len(h.scopes) >= liveMaxScopes {
			if oldest == nil {
				return nil, nil, errLiveLimit
			}
			h.evict(oldest)
		}
		p = &liveProjection{
			source: source, key: key, epoch: liveID(),
			listeners: make(map[*liveListener]struct{}),
		}
		bus := h.bus()
		if bus == nil {
			return nil, nil, errLiveLimit
		}
		p.dirty = bus.SubscribeDirty(func(kind, key string) (string, bool) {
			if source.dirty == nil {
				return "", false
			}
			return source.dirty(p.key.scope, kind, key)
		})
		h.scopes[key] = p
	}
	p.refs++
	return p, func() {
		h.mu.Lock()
		p.refs--
		p.lastUse = time.Now()
		h.mu.Unlock()
	}, nil
}

func (h *liveRegistry) evict(p *liveProjection) {
	delete(h.scopes, p.key)
	p.dirty.Close()
}

type liveProjection struct {
	source liveStream
	key    liveKey
	dirty  *fleet.DirtySubscription
	// refs and lastUse are owned by the registry mutex.
	refs    int
	lastUse time.Time

	mu          sync.Mutex
	rows        map[string]liveItem
	records     []liveItem
	meta        json.RawMessage
	cursor      string
	floorCursor string
	epoch       string
	revision    uint64
	replay      []liveDelta
	replayBytes int
	checked     time.Time
	failed      bool

	listeners map[*liveListener]struct{}
	stop      context.CancelFunc
}

func (p *liveProjection) run(ctx context.Context) {
	defer p.dirty.WakePending()
	tick := time.NewTicker(liveReconcile)
	defer tick.Stop()
	timer := time.NewTimer(liveCoalesce)
	defer timer.Stop()
	timer.Stop()
	wake := p.dirty.Wake
	var due <-chan time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-wake:
			timer.Reset(liveCoalesce)
			due = timer.C
			// The Bus still collects keys. Leave wake disabled so a
			// sustained burst cannot keep selecting it ahead of the timer.
			wake = nil
			continue
		case <-due:
			due, wake = nil, p.dirty.Wake
		case <-tick.C:
		}
		p.mu.Lock()
		if ctx.Err() == nil {
			_ = p.sync()
		}
		p.mu.Unlock()
	}
}

// sync and commit run under the projection lock. The Bus collector remains
// registered during reads, so a racing write is processed on the next pass.
func (p *liveProjection) sync() error {
	for attempt := 0; attempt < 2; attempt++ {
		keys, overflow := p.dirty.Take()
		full := p.revision == 0 || p.failed || overflow || time.Since(p.checked) >= liveReconcile
		if !full && p.source.appendRead == nil {
			for _, key := range keys {
				if key == "*" {
					full = true
					break
				}
			}
		}
		if full {
			p.checked = time.Now()
		}
		var err error
		if len(keys) != 0 || full {
			if p.source.appendRead != nil {
				err = p.syncAppend()
			} else {
				if full {
					keys = nil
				}
				err = p.syncRows(keys)
			}
		}
		if err != nil {
			p.invalidate("source_unavailable")
			return err
		}
		if !p.dirty.Overflowed() {
			p.failed = false
			return nil
		}
	}
	p.invalidate("source_busy")
	return errLiveLimit
}

func (p *liveProjection) syncRows(keys []string) error {
	models, err := p.source.load(p.key.scope, keys)
	if err != nil {
		return err
	}
	rows := make(map[string]liveItem, len(p.rows))
	if keys != nil {
		for key, row := range p.rows {
			rows[key] = row
		}
		for _, key := range keys {
			delete(rows, key)
		}
	}
	var d liveDelta
	for key, model := range models {
		raw, err := json.Marshal(model)
		if err != nil {
			return err
		}
		row := liveItem{Key: key, Value: raw, model: model}
		if prior, ok := p.rows[key]; !ok || !bytes.Equal(prior.Value, raw) {
			d.Upserts = append(d.Upserts, row)
		}
		rows[key] = row
	}
	for key := range p.rows {
		if _, ok := rows[key]; !ok {
			d.Removals = append(d.Removals, key)
		}
	}
	if len(rows) > liveMaxItems {
		return errLiveLimit
	}
	size := 0
	for _, row := range rows {
		if !validLiveItem(row) {
			return errLiveLimit
		}
		size += row.size()
	}
	meta := p.meta
	if p.source.metadata != nil {
		model, err := p.source.metadata(rows)
		if err != nil {
			return err
		}
		meta, err = json.Marshal(model)
		if err != nil {
			return err
		}
		if len(meta) > liveMaxValueBytes {
			return errLiveLimit
		}
		if !bytes.Equal(meta, p.meta) {
			d.Meta = meta
		}
	}
	if size+len(meta) > liveMaxStateBytes {
		return errLiveLimit
	}
	// A full read must succeed after an overflow before publishing a new
	// head. Keep the prior cut while a rebuild is still needed.
	if p.dirty.Overflowed() {
		return nil
	}
	p.rows, p.meta = rows, meta
	if len(d.Upserts)+len(d.Removals) > 0 || d.Meta != nil || p.revision == 0 {
		sort.Slice(d.Upserts, func(i, j int) bool { return d.Upserts[i].Key < d.Upserts[j].Key })
		sort.Strings(d.Removals)
		p.commit(d)
	}
	return nil
}

func (p *liveProjection) syncAppend() error {
	items, expired, err := p.source.appendRead(p.key.scope, p.cursor)
	if err != nil {
		return err
	}
	if expired && len(items) != 0 && p.source.appendRange != nil {
		through := items[len(items)-1].Key
		repaired, err := p.source.appendRange(p.key.scope, p.cursor, through)
		if err == nil && len(repaired) != 0 && repaired[len(repaired)-1].Key == through {
			items, expired = repaired, false
		} else if err != nil && !errors.Is(err, errLiveHistory) {
			return err
		}
	}
	if err := validateLiveItems(items); err != nil {
		return err
	}
	seen := make(map[string]bool, len(p.records)+len(items))
	if !expired {
		for _, item := range p.records {
			seen[item.Key] = true
		}
	}
	for _, item := range items {
		if seen[item.Key] {
			return errors.New("append source repeated a cursor")
		}
		seen[item.Key] = true
	}
	if p.dirty.Overflowed() {
		return nil
	}
	if expired {
		p.resetListeners("history_expired")
		p.records, p.cursor, p.floorCursor = nil, "", ""
		p.replay, p.replayBytes = nil, 0
		p.epoch, p.revision = liveID(), 0
	}
	p.records = append(p.records, items...)
	start, size := len(p.records), 0
	for start > 0 && len(p.records)-start < liveAppendTail {
		size += p.records[start-1].size()
		if size > liveMaxStateBytes {
			break
		}
		start--
	}
	if start != 0 {
		p.floorCursor = p.records[start-1].Key
		p.records = append([]liveItem(nil), p.records[start:]...)
	}
	if len(items) != 0 {
		p.cursor = items[len(items)-1].Key
	}
	if len(items) != 0 || p.revision == 0 {
		p.commit(liveDelta{Append: items, Cursor: p.cursor})
	}
	return nil
}

func (p *liveProjection) commit(d liveDelta) {
	d.Base = p.revision
	p.revision++
	d.Revision = p.revision
	// Reserve room for the type, subscription ID and epoch.
	b, err := json.Marshal(d)
	if err != nil || len(b) > liveMaxFrameBytes-256 {
		p.replay, p.replayBytes = nil, 0
		p.resetListeners("snapshot_required")
		return
	}
	d.size = len(b)
	p.replay = append(p.replay, d)
	p.replayBytes += d.size
	for len(p.replay) > liveReplayFrames || p.replayBytes > liveReplayBytes {
		p.replayBytes -= p.replay[0].size
		p.replay[0] = liveDelta{}
		p.replay = p.replay[1:]
	}
	for sub := range p.listeners {
		sub.patch(p.epoch, d)
	}
}

func (p *liveProjection) replayFrom(epoch string, rev uint64) ([]liveDelta, bool) {
	if epoch != p.epoch || rev > p.revision {
		return nil, false
	}
	if rev == p.revision {
		return nil, true
	}
	for i, d := range p.replay {
		if d.Base == rev {
			return p.replay[i:], true
		}
	}
	return nil, false
}

func (p *liveProjection) invalidate(reason string) {
	if !p.failed {
		p.resetListeners(reason)
	}
	p.failed = true
}

func (p *liveProjection) resetListeners(reason string) {
	for sub := range p.listeners {
		sub.reset(reason)
	}
}

func validLiveItem(item liveItem) bool {
	return item.Key != "" && len(item.Key) <= 160 && len(item.Value) <= liveMaxValueBytes
}

func validateLiveItems(items []liveItem) error {
	if len(items) > liveMaxItems {
		return errLiveLimit
	}
	size := 0
	for _, item := range items {
		if !validLiveItem(item) || !json.Valid(item.Value) {
			return errLiveLimit
		}
		size += item.size()
	}
	if size > liveMaxStateBytes {
		return errLiveLimit
	}
	return nil
}

func liveID() string {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		panic(fmt.Errorf("live stream random ID: %w", err))
	}
	return hex.EncodeToString(id[:])
}

func liveSession(r *http.Request) string {
	sum := sha256.Sum256([]byte("fleet-panel-live:" + operatorFrom(r)))
	return hex.EncodeToString(sum[:])
}

// liveStreamName accepts token segments separated by single dots, up to 48 bytes total.
func liveStreamName(s string) bool {
	if len(s) == 0 || len(s) > 48 {
		return false
	}
	for _, segment := range strings.Split(s, ".") {
		if !liveToken(segment, 48) {
			return false
		}
	}
	return true
}

func liveToken(s string, max int) bool {
	if len(s) == 0 || len(s) > max {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}
