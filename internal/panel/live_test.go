package panel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/fleet"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/registry"
)

func liveFixture(t *testing.T, e *testEnv, sources ...liveStream) (*liveRegistry, *httptest.Server) {
	t.Helper()
	s := &server{be: e.m, streams: newLiveRegistry(e.m.Bus)}
	s.streams.register(machineLiveStream(s))
	for _, source := range sources {
		s.streams.register(source)
	}
	mux := http.NewServeMux()
	s.routesWS(mux)
	s.routesAPI(mux)
	ts := httptest.NewServer(mux)
	t.Cleanup(func() {
		ts.Close()
		s.streams.mu.Lock()
		defer s.streams.mu.Unlock()
		for _, p := range s.streams.scopes {
			s.streams.evict(p)
		}
	})
	return s.streams, ts
}

func liveDial(t *testing.T, ts *httptest.Server, query, user string) (*websocket.Conn, context.Context) {
	t.Helper()
	return dialWithHeaders(t, "ws"+strings.TrimPrefix(ts.URL, "http")+"/ws/events"+query, http.Header{
		"Remote-User": {user},
	})
}

func liveSend(t *testing.T, ctx context.Context, c *websocket.Conn, control liveControl) {
	t.Helper()
	b, err := json.Marshal(control)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Write(ctx, websocket.MessageText, b); err != nil {
		t.Fatal(err)
	}
}

func liveRead(t *testing.T, ctx context.Context, c *websocket.Conn, v any) string {
	t.Helper()
	_, b, err := c.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, v); err != nil {
		t.Fatalf("read frame %s: %v", b, err)
	}
	return string(b)
}

func liveReadType(t *testing.T, ctx context.Context, c *websocket.Conn, typ string, into any) string {
	t.Helper()
	for {
		var m struct{ Type string }
		b := liveRead(t, ctx, c, &m)
		if m.Type == typ {
			if err := json.Unmarshal([]byte(b), into); err != nil {
				t.Fatal(err)
			}
			return b
		}
		if m.Type == "live_error" || m.Type == "live_reset" {
			t.Fatalf("waiting for %s, got %s", typ, b)
		}
	}
}

func fetchLive(t *testing.T, ts *httptest.Server, path, user, etag string, status int, into any) http.Header {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Remote-User", user)
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != status {
		t.Fatalf("%s = %d, want %d", path, resp.StatusCode, status)
	}
	if into != nil {
		if err := json.NewDecoder(resp.Body).Decode(into); err != nil {
			t.Fatal(err)
		}
	}
	return resp.Header
}

func TestLiveStreamNames(t *testing.T) {
	cases := []struct {
		name  string
		valid bool
	}{
		{"machines", true}, {"a.b", true}, {"a.b.c", true},
		{"monitor.samples", true}, {"monitor.config", true}, {"monitor.overlays", true},
		{"commands.list", true}, {"commands.output", true}, {"A_1.b-2", true},
		{strings.Repeat("a", 48), true}, {"a." + strings.Repeat("b", 46), true},
		{"", false}, {".", false}, {".a", false}, {"a.", false},
		{"a..b", false}, {"a...b", false},
		{strings.Repeat("a", 49), false}, {"a." + strings.Repeat("b", 47), false},
		{"a/b", false}, {"a b", false}, {"a:b", false}, {"a?b", false},
		{"a\\b", false}, {"a\u00e9.b", false}, {"a.b\n", false},
		{"a.b\r", false}, {"a.b\u2028", false}, {"a.b\u2029", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reg := newLiveRegistry(nil)
			panicked := false
			func() {
				defer func() { panicked = recover() != nil }()
				reg.register(liveStream{name: tc.name, load: func(string, []string) (map[string]any, error) {
					return nil, nil
				}})
			}()
			if panicked == tc.valid {
				t.Fatalf("registration panicked = %t, want %t", panicked, !tc.valid)
			}
			control := liveControl{Type: "live_subscribe", ID: "request", Stream: tc.name}
			if got := control.valid(); got != tc.valid {
				t.Fatalf("subscribe valid = %t, want %t", got, tc.valid)
			}
			var revision uint64 = 1
			control.Epoch, control.Revision = "epoch", &revision
			if got := control.valid(); got != tc.valid {
				t.Fatalf("resume valid = %t, want %t", got, tc.valid)
			}
			if tc.valid {
				source, key, status := reg.resolve(httptest.NewRequest(http.MethodGet, "/", nil), tc.name, "")
				if status != http.StatusOK || source.name != tc.name || key.stream != tc.name {
					t.Fatalf("resolve = %q, %+v, %d", source.name, key, status)
				}
			}
		})
	}
}

func TestLiveNamespacedStreamSnapshotAndSubscribe(t *testing.T) {
	e := newEnv(t)
	_, ts := liveFixture(t, e, liveStream{
		name: "monitor.samples",
		load: func(string, []string) (map[string]any, error) {
			return map[string]any{"sample": 1}, nil
		},
	})
	c, ctx := liveDial(t, ts, "?live=1", "alice")
	var hello struct {
		Live struct{ Streams map[string]string }
	}
	liveRead(t, ctx, c, &hello)
	if hello.Live.Streams["monitor.samples"] != "latest" {
		t.Fatalf("advertised streams = %v", hello.Live.Streams)
	}
	liveSend(t, ctx, c, liveControl{Type: "live_subscribe", ID: "request", Stream: "monitor.samples"})
	var ready liveReady
	liveReadType(t, ctx, c, "live_ready", &ready)
	var snap liveSnapshot
	fetchLive(t, ts, "/api/live/monitor.samples", "alice", "", 200, &snap)
	if ready.ID != "request" || snap.Epoch != ready.Epoch || snap.Revision != ready.Revision ||
		len(snap.Items) != 1 || snap.Items[0].Key != "sample" {
		t.Fatalf("ready = %+v, snapshot = %+v", ready, snap)
	}
	// Dots belong to stream names only; unscoped streams and page tokens stay strict.
	fetchLive(t, ts, "/api/live/monitor.samples?scope=a.b", "alice", "", 400, nil)
	fetchLive(t, ts, "/api/live/monitor.samples?page=a.b&offset=1", "alice", "", 400, nil)
}

func TestLiveNamespacedStreamsKeepOpaqueTokensStrict(t *testing.T) {
	var revision uint64 = 1
	for _, typ := range []string{"live_subscribe", "live_ack", "live_unsubscribe"} {
		control := liveControl{Type: typ, ID: "request"}
		if typ == "live_subscribe" {
			control.Stream = "monitor.samples"
		}
		if typ != "live_unsubscribe" {
			control.Epoch, control.Revision = "epoch", &revision
		}
		if !control.valid() {
			t.Fatalf("baseline %s rejected", typ)
		}
		control.ID = "request.id"
		if control.valid() {
			t.Fatalf("%s accepted dotted ID", typ)
		}
		control.ID, control.Epoch = "request", "epoch.id"
		if control.valid() {
			t.Fatalf("%s accepted dotted epoch", typ)
		}
	}
	if liveToken("a.b", 48) || liveToken("a.b", 32) {
		t.Fatal("opaque token validation accepted a dot")
	}
}

func TestLiveSocketMachinesAndExactLegacyFrames(t *testing.T) {
	e := newEnv(t)
	_, ts := liveFixture(t, e)
	if err := e.reg.Add(registry.Machine{ID: "gone", Role: registry.RoleWorker, Removed: true}); err != nil {
		t.Fatal(err)
	}
	old, oldCtx := liveDial(t, ts, "", "alice")
	var hello map[string]any
	if got := liveRead(t, oldCtx, old, &hello); got != `{"type":"hello"}` {
		t.Fatalf("legacy hello = %s", got)
	}
	c, ctx := liveDial(t, ts, "?live=1", "alice")
	var negotiated struct {
		Type string
		Live struct {
			Version int
			Streams map[string]string
			Session string
		}
	}
	liveRead(t, ctx, c, &negotiated)
	if negotiated.Type != "hello" || negotiated.Live.Version != 1 ||
		negotiated.Live.Streams["machines"] != "latest" || negotiated.Live.Session == "" {
		t.Fatalf("negotiation = %+v", negotiated)
	}
	liveSend(t, ctx, c, liveControl{Type: "live_subscribe", ID: "first", Stream: "machines"})
	var ready liveReady
	liveReadType(t, ctx, c, "live_ready", &ready)

	var snap liveSnapshot
	hdr := fetchLive(t, ts, "/api/live/machines", "alice", "", 200, &snap)
	etag := hdr.Get("ETag")
	if hdr.Get("X-Live-Session") != negotiated.Live.Session || snap.Epoch != ready.Epoch ||
		snap.Revision != ready.Revision || etag == "" || len(snap.Items) != 4 {
		t.Fatalf("ready = %+v, snapshot = %+v, headers = %v", ready, snap, hdr)
	}
	var meta machinesMeta
	if err := json.Unmarshal(snap.Meta, &meta); err != nil || meta.Summary.Workers != 2 || meta.ServerVersion == "" {
		t.Fatalf("machines metadata = %s, %v", snap.Meta, err)
	}
	fetchLive(t, ts, "/api/live/machines", "alice", "W/"+etag, 304, nil)
	fetchLive(t, ts, "/api/live/machines?scope=no", "alice", etag, 400, nil)
	fetchLive(t, ts, "/api/live/missing", "alice", "", 404, nil)

	// These writes happen after ready and before the browser finishes
	// installing its original snapshot.
	if err := e.m.Delete(context.Background(), "gone"); err != nil {
		t.Fatal(err)
	}
	if err := e.reg.Add(registry.Machine{ID: "insert", Role: registry.RoleWorker, Removed: true}); err != nil {
		t.Fatal(err)
	}
	e.m.PublishMachine("insert")
	// Aggregate patches in wire order even if the machine changes land in
	// two different coalescing windows on a slow machine.
	var seenRemoval, seenInsert bool
	var next uint64 = ready.Revision
	var tombstone string
	for !seenRemoval || !seenInsert || tombstone == "" {
		var f livePatch
		raw := liveRead(t, ctx, c, &f)
		switch f.Type {
		case "machine_removed":
			tombstone = raw
		case "live_patch":
			if f.ID != "first" || f.Epoch != ready.Epoch || f.Base != next || f.Revision != next+1 {
				t.Fatalf("patch order: previous revision %d, frame %s", next, raw)
			}
			next = f.Revision
			for _, key := range f.Removals {
				seenRemoval = seenRemoval || key == "gone"
			}
			for _, item := range f.Upserts {
				seenInsert = seenInsert || item.Key == "insert"
			}
			if f.Meta != nil {
				t.Fatalf("decommissioned row churn changed metadata: %s", f.Meta)
			}
		}
	}
	var oldFrame eventMsg
	oldTombstone := liveReadType(t, oldCtx, old, "machine_removed", &oldFrame)
	if tombstone != `{"type":"machine_removed","on":"gone"}` || oldTombstone != tombstone {
		t.Fatalf("tombstones = %s and %s", tombstone, oldTombstone)
	}
	liveSend(t, ctx, c, liveControl{Type: "live_ack", ID: ready.ID, Epoch: ready.Epoch, Revision: &next})
	fetchLive(t, ts, "/api/live/machines", "alice", etag, 200, &snap)
	if snap.Revision != next || snap.Epoch != ready.Epoch {
		t.Fatalf("snapshot head = %s/%d, expected %s/%d", snap.Epoch, snap.Revision, ready.Epoch, next)
	}

	// A second connection can replay from the first connection's
	// installed revision, even if it missed both legacy notifications.
	other, otherCtx := liveDial(t, ts, "?live=1", "alice")
	liveRead(t, otherCtx, other, &negotiated)
	liveSend(t, otherCtx, other, liveControl{
		Type: "live_subscribe", ID: "replay", Stream: "machines", Epoch: ready.Epoch, Revision: &ready.Revision,
	})
	var replay liveReady
	liveReadType(t, otherCtx, other, "live_ready", &replay)
	if replay.ReplayFrom == nil || *replay.ReplayFrom != ready.Revision || replay.Revision != next {
		t.Fatalf("replay ready = %+v", replay)
	}
	for base := ready.Revision; base < next; base++ {
		var patch livePatch
		liveReadType(t, otherCtx, other, "live_patch", &patch)
		if patch.Base != base || patch.Revision != base+1 {
			t.Fatalf("replayed patch = %+v", patch)
		}
	}
	liveSend(t, otherCtx, other, liveControl{Type: "live_unsubscribe", ID: "replay"})
}

func TestLiveValidationAndScopedSnapshotAuthorization(t *testing.T) {
	e := newEnv(t)
	authorize := func(r *http.Request, scope string) error {
		if operatorFrom(r) != "alice" || scope != "private" {
			return fleet.ErrForbidden
		}
		return nil
	}
	var updated atomic.Bool
	reg, ts := liveFixture(t, e, liveStream{
		name:  "scoped",
		dirty: func(scope, kind, key string) (string, bool) { return key, scope == "private" && kind == "test-page" },
		normalize: func(scope string) (string, error) {
			if scope == "" {
				return "", fleet.ErrBadRequest
			}
			return strings.ToLower(scope), nil
		},
		authorize: authorize,
		load: func(_ string, keys []string) (map[string]any, error) {
			if keys == nil {
				for i := 0; i < 180; i++ {
					keys = append(keys, fmt.Sprint(i))
				}
			}
			rows := make(map[string]any, len(keys))
			for _, key := range keys {
				rows[key] = "payload"
				if key == "99" && updated.Load() {
					rows[key] = "updated"
				}
			}
			return rows, nil
		},
	})
	fetchLive(t, ts, "/api/live/scoped?scope=private", "bob", "", 403, nil)
	fetchLive(t, ts, "/api/live/scoped", "alice", "", 400, nil)
	c, ctx := liveDial(t, ts, "?live=1", "bob")
	var hello map[string]any
	liveRead(t, ctx, c, &hello)
	liveSend(t, ctx, c, liveControl{Type: "live_subscribe", ID: "req", Stream: "scoped", Scope: "private"})
	var denied liveErrorFrame
	raw := liveRead(t, ctx, c, &denied)
	if denied.Type != "live_error" || denied.Status != 403 || strings.Contains(raw, "private") {
		t.Fatalf("denied frame = %s", raw)
	}
	liveSend(t, ctx, c, liveControl{Type: "live_subscribe", ID: "missing", Stream: "unknown"})
	liveRead(t, ctx, c, &denied)
	if denied.Status != 404 {
		t.Fatalf("missing stream = %+v", denied)
	}
	if err := c.Write(ctx, websocket.MessageText, []byte(`{"type":"live_subscribe","id":"bad","stream":"machines","unknown":1}`)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.Read(ctx); websocket.CloseStatus(err) != websocket.StatusPolicyViolation {
		t.Fatalf("invalid control: %v", err)
	}

	var first, second liveSnapshot
	hdr := fetchLive(t, ts, "/api/live/scoped?scope=PRIVATE", "alice", "", 200, &first)
	if first.Page == "" || first.Next != livePageItems || len(first.Items) != first.Next {
		t.Fatalf("first page has %d items with page=%q and next=%d", len(first.Items), first.Page, first.Next)
	}
	path := fmt.Sprintf("/api/live/scoped?scope=private&page=%s&offset=%d", url.QueryEscape(first.Page), first.Next)
	fetchLive(t, ts, path, "bob", hdr.Get("ETag"), 403, nil)
	updated.Store(true)
	e.m.Bus().MarkDirty("test-page", "99")
	var newer liveSnapshot
	fetchLive(t, ts, "/api/live/scoped?scope=private", "alice", hdr.Get("ETag"), 200, &newer)
	if newer.Revision <= first.Revision {
		t.Fatalf("new snapshot revision %d did not advance beyond %d", newer.Revision, first.Revision)
	}
	fetchLive(t, ts, path, "alice", "", 200, &second)
	if first.Epoch != second.Epoch || first.Revision != second.Revision ||
		len(first.Items)+len(second.Items) != 180 || second.Next != 0 ||
		second.Items[len(second.Items)-1].Key != "99" ||
		string(second.Items[len(second.Items)-1].Value) != `"payload"` {
		t.Fatalf("second page is outside first cut: %d items, %+v", len(second.Items), second)
	}
	reg.mu.Lock()
	cut := reg.cuts[first.Page]
	cut.expires = time.Now().Add(-1)
	reg.cuts[first.Page] = cut
	reg.mu.Unlock()
	var expired errorBody
	fetchLive(t, ts, path, "alice", "", 409, &expired)
	if expired.Error != "snapshot_expired" {
		t.Fatalf("expired page = %+v", expired)
	}
}

func TestLiveOverflowRebuildAndMissedDirtySignal(t *testing.T) {
	e := newEnv(t)
	var ownerMu sync.Mutex
	value := "old"
	var fullReads, keyedReads int
	entered, unblock := make(chan struct{}), make(chan struct{})
	reg, ts := liveFixture(t, e, liveStream{
		name:  "rebuild",
		dirty: func(_, kind, key string) (string, bool) { return key, kind == "test-dirty" },
		load: func(_ string, keys []string) (map[string]any, error) {
			ownerMu.Lock()
			read := value
			if keys == nil {
				fullReads++
			} else {
				keyedReads++
			}
			first := fullReads == 1 && keyedReads == 0
			ownerMu.Unlock()
			if first {
				close(entered)
				<-unblock
			}
			return map[string]any{"row": read}, nil
		},
	})
	c, ctx := liveDial(t, ts, "?live=1", "alice")
	var hello map[string]any
	liveRead(t, ctx, c, &hello)
	liveSend(t, ctx, c, liveControl{Type: "live_subscribe", ID: "active", Stream: "rebuild"})
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	ownerMu.Lock()
	value = "overflow recovery"
	ownerMu.Unlock()
	for i := 0; i < 4096; i++ {
		e.m.Bus().MarkDirty("test-dirty", fmt.Sprint(i))
	}
	close(unblock)
	var ready liveReady
	liveReadType(t, ctx, c, "live_ready", &ready)
	var snap liveSnapshot
	fetchLive(t, ts, "/api/live/rebuild", "alice", "", 200, &snap)
	ownerMu.Lock()
	if fullReads != 2 || keyedReads != 0 || string(snap.Items[0].Value) != `"overflow recovery"` {
		t.Errorf("reads full=%d keyed=%d, snapshot = %+v", fullReads, keyedReads, snap)
	}
	value = "notification lost"
	ownerMu.Unlock()

	reg.mu.Lock()
	p := reg.scopes[liveKey{stream: "rebuild"}]
	reg.mu.Unlock()
	p.mu.Lock()
	p.checked = time.Now().Add(-liveReconcile)
	p.mu.Unlock()
	fetchLive(t, ts, "/api/live/rebuild", "alice", "", 200, &snap)
	var patch livePatch
	liveReadType(t, ctx, c, "live_patch", &patch)
	if patch.Base != ready.Revision || patch.Revision != snap.Revision ||
		len(patch.Upserts) != 1 || string(patch.Upserts[0].Value) != `"notification lost"` {
		t.Fatalf("reconciled patch = %+v at snapshot revision %d", patch, snap.Revision)
	}
}

func TestLiveAppendHistoryExpiryAndDurableRange(t *testing.T) {
	e := newEnv(t)
	var ownerMu sync.Mutex
	records := []liveItem{{Key: "a", Value: json.RawMessage("1")}}
	read := func(_, after string) ([]liveItem, bool, error) {
		ownerMu.Lock()
		defer ownerMu.Unlock()
		for i, item := range records {
			if item.Key == after {
				return append([]liveItem(nil), records[i+1:]...), false, nil
			}
		}
		return append([]liveItem(nil), records...), after != "", nil
	}
	source := liveStream{
		name:       "append",
		dirty:      func(_, kind, key string) (string, bool) { return key, kind == "append-dirty" },
		appendRead: read,
	}
	durable := source
	durable.name = "durable"
	durable.appendRange = func(_, after, through string) ([]liveItem, error) {
		if after == "a" && through == "c" {
			return []liveItem{{Key: "b", Value: json.RawMessage("2")}, {Key: "c", Value: json.RawMessage("3")}}, nil
		}
		return nil, errLiveHistory
	}
	_, ts := liveFixture(t, e, source, durable)
	c, ctx := liveDial(t, ts, "?live=1", "alice")
	var hello map[string]any
	liveRead(t, ctx, c, &hello)
	liveSend(t, ctx, c, liveControl{Type: "live_subscribe", ID: "reader", Stream: "append"})
	var ready liveReady
	liveReadType(t, ctx, c, "live_ready", &ready)
	fetchLive(t, ts, "/api/live/durable", "alice", "", 200, nil)
	ownerMu.Lock()
	records = []liveItem{{Key: "c", Value: json.RawMessage("3")}}
	ownerMu.Unlock()
	e.m.Bus().MarkDirty("append-dirty", "record")
	var body errorBody
	fetchLive(t, ts, "/api/live/append?after=a", "alice", "", http.StatusGone, &body)
	if body.Error != "history_expired" {
		t.Fatalf("history gap = %+v", body)
	}
	var reset liveErrorFrame
	liveRead(t, ctx, c, &reset)
	if reset.Type != "live_reset" || reset.Reason != "history_expired" {
		t.Fatalf("append reset = %+v", reset)
	}
	var snap liveSnapshot
	fetchLive(t, ts, "/api/live/append", "alice", "", 200, &snap)
	if snap.Epoch == ready.Epoch || snap.Cursor != "c" {
		t.Fatalf("expired append baseline = %+v", snap)
	}
	fetchLive(t, ts, "/api/live/durable?after=a", "alice", "", 200, &snap)
	if snap.After != "a" || snap.Cursor != "c" || len(snap.Items) != 2 || snap.Items[0].Key != "b" {
		t.Fatalf("durable recovery = %+v", snap)
	}
}

func TestLiveQueueByteLimitsAndAckValidation(t *testing.T) {
	q := &liveQueue{frames: make(chan liveOutbound, liveQueuedFrames), lagged: make(chan struct{})}
	for len(q.frames) < liveQueuedFrames {
		select {
		case <-q.lagged:
			goto overflow
		default:
			q.enqueue(strings.Repeat("x", liveMaxFrameBytes-2), liveOutbound{})
		}
	}
	t.Fatal("wire byte limit did not trip before frame count")
overflow:
	if q.bytes > liveQueuedBytes || len(q.frames) != liveQueuedBytes/liveMaxFrameBytes {
		t.Fatalf("queue = %d frames, %d bytes", len(q.frames), q.bytes)
	}
	listener := &liveListener{id: "s"}
	s := liveSocket{outBytes: liveOutstandingMax, subs: map[string]*liveSent{
		"s": {listener: listener, head: &liveHead{ID: "s", Epoch: "epoch", Revision: 5}, pending: []livePending{
			{revision: 4, bytes: 42}, {revision: 5, bytes: liveOutstandingMax - 42},
		}},
	}}
	stopped := &liveListener{id: "s"}
	if err := s.write(context.Background(), nil, liveOutbound{listener: stopped, patch: true}); err != nil {
		t.Fatalf("queued patch from a replaced subscription: %v", err)
	}
	if err := s.write(context.Background(), nil, liveOutbound{listener: listener, patch: true, frame: []byte("frame")}); !errors.Is(err, errLiveLimit) {
		t.Fatalf("outstanding limit = %v", err)
	}
	rev := uint64(6)
	ack := liveControl{Type: "live_ack", ID: "s", Epoch: "epoch", Revision: &rev}
	if s.control(ack) {
		t.Fatal("accepted acknowledgement ahead of writer")
	}
	rev = 4
	if !s.control(ack) || s.outBytes != liveOutstandingMax-42 {
		t.Fatal("cumulative acknowledgement did not release its prefix")
	}
	rev = 5
	if !s.control(ack) || s.outBytes != 0 {
		t.Fatal("cumulative acknowledgement did not release remainder")
	}
}

func TestLiveChangeDuringProjectionSchedulesAnotherPass(t *testing.T) {
	e := newEnv(t)
	var owner atomic.Int64
	entered, unblock := make(chan struct{}), make(chan struct{})
	_, ts := liveFixture(t, e, liveStream{
		name:  "racing",
		dirty: func(_, kind, key string) (string, bool) { return key, kind == "test-race" },
		load: func(_ string, keys []string) (map[string]any, error) {
			value := owner.Load()
			if keys == nil && value == 0 {
				close(entered)
				<-unblock
			}
			return map[string]any{"row": value}, nil
		},
	})
	c, ctx := liveDial(t, ts, "?live=1", "alice")
	var hello map[string]any
	liveRead(t, ctx, c, &hello)
	liveSend(t, ctx, c, liveControl{Type: "live_subscribe", ID: "s", Stream: "racing"})
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	// The first read has already captured 0. Coalescing should read the
	// current value once and deliver it after that initial cut.
	for i := int64(1); i <= 4096; i++ {
		owner.Store(i)
		e.m.Bus().MarkDirty("test-race", "row")
	}
	close(unblock)
	var ready liveReady
	liveReadType(t, ctx, c, "live_ready", &ready)
	var patch livePatch
	liveReadType(t, ctx, c, "live_patch", &patch)
	if patch.Base != ready.Revision || patch.Revision != ready.Revision+1 ||
		len(patch.Upserts) != 1 || string(patch.Upserts[0].Value) != "4096" {
		t.Fatalf("patch after racily updated projection = %+v", patch)
	}
}
