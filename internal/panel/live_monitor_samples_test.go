package panel

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/fleet"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/monitor"
	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/probe"
)

type fakeMonitorStore struct{}

func (fakeMonitorStore) Write(context.Context, []monitor.Sample) error { return nil }
func (fakeMonitorStore) QueryRange(context.Context, monitor.HistoryQuery) ([]monitor.HistorySeries, error) {
	return nil, nil
}

func decodeMonitorPiece(t *testing.T, item liveItem) monitorSamplePiece {
	t.Helper()
	var p monitorSamplePiece
	if err := json.Unmarshal(item.Value, &p); err != nil {
		t.Fatalf("unmarshal monitor sample piece %q: %v", item.Key, err)
	}
	return p
}

func makeMonitorSamples(base time.Time, count int, step time.Duration, errStr string) []monitor.Sample {
	out := make([]monitor.Sample, 0, count)
	for i := 0; i < count; i++ {
		at := base.Add(time.Duration(i) * step)
		out = append(out, monitor.Sample{
			Agent:      "mon1",
			HistoryKey: "198.51.100.1|",
			Result: probe.Result{
				TargetID: "t1",
				Type:     probe.TypeICMP,
				Time:     at,
				OK:       errStr == "",
				Latency:  time.Duration(10+i%20) * time.Millisecond,
				Error:    errStr,
			},
		})
	}
	return out
}

func TestMonitorSampleSnapshotBandsAndEmptyColdStart(t *testing.T) {
	e := newObsEnv(t, nil)
	now := time.Now().UTC()

	// Cold start with no readings and no durable store: both recent 60 s and
	// older 540 s bands are complete empty reads (incomplete == false).
	var emptySnap liveSnapshot
	if code, _ := e.req("GET", "/api/live/monitor.samples", nil, &emptySnap); code != http.StatusOK {
		t.Fatalf("empty baseline GET = %d", code)
	}
	if len(emptySnap.Items) != 1 || emptySnap.Cursor == "" {
		t.Fatalf("empty baseline items = %+v, cursor=%q", emptySnap.Items, emptySnap.Cursor)
	}
	emptyPiece := decodeMonitorPiece(t, emptySnap.Items[0])
	if emptyPiece.Incomplete || len(emptyPiece.Points) != 0 || emptyPiece.CoveredFrom == nil {
		t.Fatalf("empty baseline piece = %+v, want complete empty cut", emptyPiece)
	}

	var emptyOlder liveSnapshot
	olderPath := "/api/live/monitor.samples?scope=" + url.QueryEscape("older:"+emptySnap.Cursor)
	if code, _ := e.req("GET", olderPath, nil, &emptyOlder); code != http.StatusOK {
		t.Fatalf("empty older GET = %d", code)
	}
	if len(emptyOlder.Items) != 1 || emptyOlder.Cursor != emptySnap.Cursor {
		t.Fatalf("empty older snap = %+v", emptyOlder)
	}
	emptyOlderPiece := decodeMonitorPiece(t, emptyOlder.Items[0])
	if emptyOlderPiece.Incomplete || len(emptyOlderPiece.Points) != 0 || emptyOlderPiece.CoveredFrom == nil {
		t.Fatalf("empty older piece = %+v, want complete empty cut", emptyOlderPiece)
	}

	// Healthy fixture with readings throughout the last 600 s:
	// recent 60 s bootstrap returns only [-60s, 0], older band returns [-600s, -60s).
	ePop := newObsEnv(t, nil)
	now = time.Now().UTC()
	if err := ePop.obs.Series.Write(context.Background(), makeMonitorSamples(now.Add(-590*time.Second), 20, 29*time.Second, "")); err != nil {
		t.Fatal(err)
	}
	var boot liveSnapshot
	if code, _ := ePop.req("GET", "/api/live/monitor.samples", nil, &boot); code != http.StatusOK {
		t.Fatalf("populated baseline GET = %d", code)
	}
	bootCursor, ok := parseMonitorCursor(boot.Cursor)
	if !ok {
		t.Fatalf("invalid baseline cursor %q", boot.Cursor)
	}
	var bootPts []fleet.LivePoint
	for _, it := range boot.Items {
		p := decodeMonitorPiece(t, it)
		if p.Incomplete {
			t.Fatalf("healthy bootstrap unexpectedly incomplete: %+v", p)
		}
		bootPts = append(bootPts, p.Points...)
	}
	if len(bootPts) == 0 || len(bootPts) >= 20 {
		t.Fatalf("bootstrap point count = %d, want subset in recent 60 s", len(bootPts))
	}
	boundary := bootCursor.at.Add(-defaultWindowSec * time.Second)
	for _, pt := range bootPts {
		if pt.T.Before(boundary) {
			t.Fatalf("bootstrap included point before 60 s boundary: %v < %v", pt.T, boundary)
		}
		if pt.ID == "" {
			t.Fatalf("bootstrap point missing stable ID: %+v", pt)
		}
	}

	var older liveSnapshot
	if code, _ := ePop.req("GET", "/api/live/monitor.samples?scope="+url.QueryEscape("older:"+boot.Cursor), nil, &older); code != http.StatusOK {
		t.Fatalf("populated older GET = %d", code)
	}
	if older.Cursor != boot.Cursor {
		t.Fatalf("older cursor = %q, want %q", older.Cursor, boot.Cursor)
	}
	var olderPts []fleet.LivePoint
	for _, it := range older.Items {
		p := decodeMonitorPiece(t, it)
		if p.Incomplete {
			t.Fatalf("healthy older cut unexpectedly incomplete: %+v", p)
		}
		olderPts = append(olderPts, p.Points...)
	}
	if len(olderPts)+len(bootPts) != 20 {
		t.Fatalf("older(%d) + boot(%d) = %d, want 20", len(olderPts), len(bootPts), len(olderPts)+len(bootPts))
	}
	seenIDs := make(map[string]bool)
	for _, pt := range olderPts {
		if !pt.T.Before(boundary) {
			t.Fatalf("older point at/after boundary: %v >= %v", pt.T, boundary)
		}
		if pt.ID == "" || seenIDs[pt.ID] {
			t.Fatalf("bad/duplicate older point ID %q", pt.ID)
		}
		seenIDs[pt.ID] = true
	}
	for _, pt := range bootPts {
		if seenIDs[pt.ID] {
			t.Fatalf("bootstrap and older band duplicated point ID %q", pt.ID)
		}
	}

	// Legacy /api/monitor/live?window=600 remains operational.
	var legacy struct {
		WindowSec int                `json:"window_sec"`
		Series    []fleet.SeriesData `json:"series"`
	}
	if code, _ := ePop.req("GET", "/api/monitor/live?window=600", nil, &legacy); code != http.StatusOK {
		t.Fatalf("legacy full GET = %d", code)
	}
	if legacy.WindowSec != 600 || len(legacy.Series) != 1 || len(legacy.Series[0].Points) != 20 {
		t.Fatalf("legacy full response = %+v", legacy)
	}
}

func TestMonitorSamplePartialCutsCoverageAndStableIDs(t *testing.T) {
	// 1. Durable store present + Series started late -> partial cut marks
	// before_series_start and reports covered_from == cut.Started while keeping retained rows.
	e := newObsEnv(t, func(_ *obsEnv, o *fleet.Observe) {
		o.Store = fakeMonitorStore{}
	})
	now := time.Now().UTC()
	if err := e.obs.Series.Write(context.Background(), makeMonitorSamples(now.Add(-5*time.Second), 3, time.Second, "")); err != nil {
		t.Fatal(err)
	}
	var boot liveSnapshot
	if code, _ := e.req("GET", "/api/live/monitor.samples", nil, &boot); code != http.StatusOK {
		t.Fatalf("store-backed baseline GET = %d", code)
	}
	bootPiece := decodeMonitorPiece(t, boot.Items[0])
	if !bootPiece.Incomplete || bootPiece.Loss != "before_series_start" || bootPiece.CoveredFrom == nil || len(bootPiece.Points) != 3 {
		t.Fatalf("store-backed baseline piece = %+v, want incomplete before_series_start with 3 retained points", bootPiece)
	}
	// before_series_start is unverified (the store may still hold it), not a
	// confirmed loss: the client must not raise the persistent warning for it.
	if !bootPiece.Unverified || bootPiece.Started == nil {
		t.Fatalf("store-backed baseline piece = %+v, want unverified with a started boundary", bootPiece)
	}
	// Stable identity check across repeat band reads.
	var repeat liveSnapshot
	if code, _ := e.req("GET", "/api/live/monitor.samples", nil, &repeat); code != http.StatusOK {
		t.Fatalf("repeat baseline GET = %d", code)
	}
	repeatPiece := decodeMonitorPiece(t, repeat.Items[0])
	for i := range bootPiece.Points {
		if bootPiece.Points[i].ID != repeatPiece.Points[i].ID {
			t.Fatalf("point ID changed across reads: %q vs %q", bootPiece.Points[i].ID, repeatPiece.Points[i].ID)
		}
	}

	var olderStore liveSnapshot
	if code, _ := e.req("GET", "/api/live/monitor.samples?scope="+url.QueryEscape("older:"+boot.Cursor), nil, &olderStore); code != http.StatusOK {
		t.Fatalf("store-backed older GET = %d", code)
	}
	olderPiece := decodeMonitorPiece(t, olderStore.Items[0])
	if !olderPiece.Incomplete || olderPiece.Loss != "before_series_start" || olderPiece.CoveredFrom == nil || !olderPiece.CoveredFrom.Equal(*olderPiece.To) {
		t.Fatalf("store-backed older piece = %+v, want incomplete with covered_from == to", olderPiece)
	}

	// 2. Oversized point makes all pieces in the cut consistently incomplete.
	eBig := newObsEnv(t, nil)
	bigErr := strings.Repeat("x", monitorChunkBytes)
	if err := eBig.obs.Series.Write(context.Background(), []monitor.Sample{
		makeMonitorSamples(now.Add(-4*time.Second), 1, time.Second, strings.Repeat("a", 60*1024))[0],
		makeMonitorSamples(now.Add(-3*time.Second), 1, time.Second, strings.Repeat("b", 60*1024))[0],
		makeMonitorSamples(now.Add(-2*time.Second), 1, time.Second, bigErr)[0],
	}); err != nil {
		t.Fatal(err)
	}
	var bigSnap liveSnapshot
	if code, _ := eBig.req("GET", "/api/live/monitor.samples", nil, &bigSnap); code != http.StatusOK {
		t.Fatalf("oversized baseline GET = %d", code)
	}
	if len(bigSnap.Items) != 2 {
		t.Fatalf("expected 2 pieces after chunk split, got %d", len(bigSnap.Items))
	}
	for i, item := range bigSnap.Items {
		p := decodeMonitorPiece(t, item)
		if !p.Incomplete || p.Loss != "oversized_point" || p.CoveredFrom != nil {
			t.Fatalf("piece %d = %+v, want consistent incomplete oversized_point without covered_from", i, p)
		}
	}

	// 3. Capacity eviction degradation returns retained rows and marks loss=capacity.
	eCap := newObsEnv(t, nil)
	// Write > 12 MiB of samples across [-500s, -1s] so trimArrivals sets cutOff.
	payload := strings.Repeat("c", 16*1024)
	for batch := 0; batch < 10; batch++ {
		samples := makeMonitorSamples(now.Add(time.Duration(-500+batch*50)*time.Second), 100, 400*time.Millisecond, payload)
		if err := eCap.obs.Series.Write(context.Background(), samples); err != nil {
			t.Fatal(err)
		}
	}
	var capBoot liveSnapshot
	if code, _ := eCap.req("GET", "/api/live/monitor.samples", nil, &capBoot); code != http.StatusOK {
		t.Fatalf("capacity baseline GET = %d", code)
	}
	var capOlder liveSnapshot
	if code, _ := eCap.req("GET", "/api/live/monitor.samples?scope="+url.QueryEscape("older:"+capBoot.Cursor), nil, &capOlder); code != http.StatusOK {
		t.Fatalf("capacity older GET = %d", code)
	}
	capPiece := decodeMonitorPiece(t, capOlder.Items[0])
	if !capPiece.Incomplete || capPiece.Loss != "capacity" || capPiece.CoveredFrom != nil || len(capPiece.Points) == 0 {
		t.Fatalf("capacity older piece = %+v, want incomplete capacity cut with retained rows", capPiece)
	}
	// A capacity drop is a confirmed loss, never unverified.
	if capPiece.Unverified {
		t.Fatalf("capacity older piece unexpectedly marked unverified: %+v", capPiece)
	}

	// 4. Retention degradation coverage helper check (server running > 10 min, cursor 2 min old).
	startedLongAgo := now.Add(-20 * time.Minute)
	cursorAt := now.Add(-2 * time.Minute)
	from := cursorAt.Add(-maxWindowSec * time.Second)
	to := cursorAt.Add(-defaultWindowSec * time.Second)
	cov := monitorSampleBandCoverage(&fleet.Observe{}, from, to, fleet.SeriesCut{
		Now:     now,
		Started: startedLongAgo,
	})
	wantCovered := now.Add(-fleet.DefaultSeriesRetention)
	if !cov.incomplete || cov.loss != "retention" || cov.coveredFrom == nil || !cov.coveredFrom.Equal(wantCovered) {
		t.Fatalf("retention coverage = %+v, want incomplete loss=retention coveredFrom=%v", cov, wantCovered)
	}
	// Retention loss is confirmed, not unverified.
	if cov.unverified {
		t.Fatalf("retention coverage unexpectedly unverified: %+v", cov)
	}
}

func TestMonitorSamplePaginationExpiryAndCursorValidation(t *testing.T) {
	e := newObsEnv(t, nil)
	now := time.Now().UTC()

	// Write enough ~10 KiB samples in the older band so monitorSampleItems splits
	// into > 128 items (forcing server-side pagination across pages).
	errPayload := strings.Repeat("p", 10*1024)
	for i := 0; i < 150; i++ {
		at := now.Add(-300*time.Second + time.Duration(i)*time.Second)
		if err := e.obs.Series.Write(context.Background(), makeMonitorSamples(at, 1, time.Second, fmt.Sprintf("%s-%03d", errPayload, i))); err != nil {
			t.Fatal(err)
		}
	}
	var boot liveSnapshot
	if code, _ := e.req("GET", "/api/live/monitor.samples", nil, &boot); code != http.StatusOK {
		t.Fatalf("paged baseline GET = %d", code)
	}

	var p1 liveSnapshot
	baseOlder := "/api/live/monitor.samples?scope=" + url.QueryEscape("older:"+boot.Cursor)
	if code, _ := e.req("GET", baseOlder, nil, &p1); code != http.StatusOK {
		t.Fatalf("older page 1 GET = %d", code)
	}
	if p1.Page == "" || p1.Next == 0 || p1.Cursor != boot.Cursor {
		t.Fatalf("older page 1 = %+v, want paginated cut", p1)
	}
	allItems := append([]liveItem(nil), p1.Items...)
	cur := p1
	pages := 1
	for cur.Next != 0 {
		nextURL := fmt.Sprintf("%s&page=%s&offset=%d", baseOlder, url.QueryEscape(cur.Page), cur.Next)
		var nextPage liveSnapshot
		if code, _ := e.req("GET", nextURL, nil, &nextPage); code != http.StatusOK {
			t.Fatalf("older page %d GET = %d", pages+1, code)
		}
		if nextPage.Epoch != p1.Epoch || nextPage.Cursor != p1.Cursor {
			t.Fatalf("older page %d = %+v, want matching epoch/cursor", pages+1, nextPage)
		}
		allItems = append(allItems, nextPage.Items...)
		cur = nextPage
		pages++
	}
	if pages < 2 {
		t.Fatalf("expected multi-page older response, got %d page(s)", pages)
	}
	var allOlder []fleet.LivePoint
	for _, it := range allItems {
		piece := decodeMonitorPiece(t, it)
		if piece.Incomplete {
			t.Fatalf("paged piece unexpectedly incomplete: %+v", piece)
		}
		allOlder = append(allOlder, piece.Points...)
	}
	if len(allOlder) != 150 {
		t.Fatalf("paged older point count = %d, want 150", len(allOlder))
	}

	// Issue 4: a second reader (or retry) of the SAME cursor must get page 1
	// from the same coherent cut that later pages come from. The dedup hit
	// returns the stored cut's token and its page 1, not a freshly spliced one.
	var p1b liveSnapshot
	if code, _ := e.req("GET", baseOlder, nil, &p1b); code != http.StatusOK {
		t.Fatalf("second older page 1 GET = %d", code)
	}
	if p1b.Page != p1.Page || p1b.Next != p1.Next || p1b.Cursor != p1.Cursor || p1b.Epoch != p1.Epoch {
		t.Fatalf("second older page 1 = %+v, want same coherent cut as %+v", p1b, p1)
	}
	if len(p1b.Items) != len(p1.Items) {
		t.Fatalf("second older page 1 items = %d, want %d (same cut)", len(p1b.Items), len(p1.Items))
	}
	for i := range p1.Items {
		if p1b.Items[i].Key != p1.Items[i].Key || string(p1b.Items[i].Value) != string(p1.Items[i].Value) {
			t.Fatalf("second older page 1 item %d diverged from the first read", i)
		}
	}
	// Paging the second reader's token yields the same full, coherent cut.
	coherent := append([]liveItem(nil), p1b.Items...)
	for cur := p1b; cur.Next != 0; {
		nextURL := fmt.Sprintf("%s&page=%s&offset=%d", baseOlder, url.QueryEscape(cur.Page), cur.Next)
		var np liveSnapshot
		if code, _ := e.req("GET", nextURL, nil, &np); code != http.StatusOK {
			t.Fatalf("second reader page GET = %d", code)
		}
		if np.Epoch != p1b.Epoch || np.Cursor != p1b.Cursor {
			t.Fatalf("second reader page = %+v, want matching epoch/cursor", np)
		}
		coherent = append(coherent, np.Items...)
		cur = np
	}
	var coherentPts []fleet.LivePoint
	for _, it := range coherent {
		coherentPts = append(coherentPts, decodeMonitorPiece(t, it).Points...)
	}
	if len(coherentPts) != 150 {
		t.Fatalf("second reader coherent point count = %d, want 150", len(coherentPts))
	}

	// Unknown/expired page token returns 409 snapshot_expired (transient, distinct from 410).
	expiredPageURL := fmt.Sprintf("%s&page=%s&offset=%d", baseOlder, strings.Repeat("a", 32), p1.Next)
	var errResp errorBody
	if code, _ := e.req("GET", expiredPageURL, nil, &errResp); code != http.StatusConflict || errResp.Error != "snapshot_expired" {
		t.Fatalf("expired page = %d %+v, want 409 snapshot_expired", code, errResp)
	}

	// Cursor validation and expiration -> 410 history_expired vs 400 invalid.
	parsed, ok := parseMonitorCursor(boot.Cursor)
	if !ok {
		t.Fatalf("parseMonitorCursor failed")
	}
	for _, tc := range []struct {
		name   string
		scope  string
		status int
		err    string
	}{
		{"bad format", "older:not-a-cursor", 400, "invalid_scope"},
		{"wrong epoch", "older:" + (monitorCursor{strings.Repeat("0", 32), parsed.seq, parsed.at}).String(), 410, "history_expired"},
		{"future timestamp", "older:" + (monitorCursor{parsed.epoch, parsed.seq, parsed.at.Add(time.Minute)}).String(), 410, "history_expired"},
		{"future seq", "older:" + (monitorCursor{parsed.epoch, parsed.seq + 99, parsed.at}).String(), 410, "history_expired"},
		{"past older overlap", "older:" + (monitorCursor{parsed.epoch, parsed.seq, now.Add(-545 * time.Second)}).String(), 410, "history_expired"},
		{"past retention", "older:" + (monitorCursor{parsed.epoch, parsed.seq, now.Add(-11 * time.Minute)}).String(), 410, "history_expired"},
	} {
		var body errorBody
		code, _ := e.req("GET", "/api/live/monitor.samples?scope="+url.QueryEscape(tc.scope), nil, &body)
		if code != tc.status || body.Error != tc.err {
			t.Errorf("%s: got %d %+v, want %d %s", tc.name, code, body, tc.status, tc.err)
		}
	}
}

func TestMonitorSampleLiveStreamAppendLateArrivalAndReset(t *testing.T) {
	e := newObsEnv(t, nil)
	c, ctx := liveDial(t, e.srv, "?live=1", "alice")
	var hello map[string]any
	liveRead(t, ctx, c, &hello)
	liveSend(t, ctx, c, liveControl{Type: "live_subscribe", ID: "mon", Stream: monitorSamples})
	var ready liveReady
	liveReadType(t, ctx, c, "live_ready", &ready)

	var boot liveSnapshot
	if code, _ := e.req("GET", "/api/live/monitor.samples", nil, &boot); code != http.StatusOK {
		t.Fatalf("initial baseline GET = %d", code)
	}
	now := time.Now().UTC()
	// Write a sample plus a late arrival with an older capture time (-120 s).
	if err := e.obs.Series.Write(context.Background(), []monitor.Sample{
		makeMonitorSamples(now.Add(-2*time.Second), 1, time.Second, "")[0],
		makeMonitorSamples(now.Add(-120*time.Second), 1, time.Second, "")[0],
	}); err != nil {
		t.Fatal(err)
	}

	var patch livePatch
	liveReadType(t, ctx, c, "live_patch", &patch)
	if patch.Base != ready.Revision || len(patch.Append) == 0 {
		t.Fatalf("unexpected patch = %+v", patch)
	}
	var patchPts []fleet.LivePoint
	for _, it := range patch.Append {
		piece := decodeMonitorPiece(t, it)
		if piece.Incomplete {
			t.Fatalf("patch piece unexpectedly incomplete: %+v", piece)
		}
		patchPts = append(patchPts, piece.Points...)
	}
	if len(patchPts) != 2 {
		t.Fatalf("patch point count = %d, want 2 (including late arrival)", len(patchPts))
	}

	// Cursor-based ?after= recovery returns exact delta after boot.Cursor.
	var delta liveSnapshot
	if code, _ := e.req("GET", "/api/live/monitor.samples?after="+url.QueryEscape(boot.Cursor), nil, &delta); code != http.StatusOK {
		t.Fatalf("after GET = %d", code)
	}
	if delta.Cursor != patch.Cursor || len(delta.Items) == 0 {
		t.Fatalf("after delta = %+v, want cursor %q", delta, patch.Cursor)
	}

	// Replace Series with a fresh epoch -> WS emits live_reset(history_expired),
	// ?after=old returns 410 history_expired, and a fresh baseline succeeds cleanly.
	freshSeries := fleet.NewSeries(0)
	if err := freshSeries.Write(context.Background(), makeMonitorSamples(now.Add(-10*time.Second), 2, time.Second, "")); err != nil {
		t.Fatal(err)
	}
	e.obs.Series = freshSeries
	time.Sleep(monitorBatchPeriod + 50*time.Millisecond)
	e.m.Bus().MarkDirty(fleet.EventMonitorSamples, "")
	var resetFrame liveErrorFrame
	liveRead(t, ctx, c, &resetFrame)
	if resetFrame.Type != "live_reset" || resetFrame.Reason != "history_expired" {
		t.Fatalf("post-reset WS frame = %+v, want live_reset history_expired", resetFrame)
	}
	var errBodyResp errorBody
	if code, _ := e.req("GET", "/api/live/monitor.samples?after="+url.QueryEscape(boot.Cursor), nil, &errBodyResp); code != http.StatusGone || errBodyResp.Error != "history_expired" {
		t.Fatalf("post-reset after GET = %d %+v, want 410 history_expired", code, errBodyResp)
	}
	var resetBoot liveSnapshot
	if code, _ := e.req("GET", "/api/live/monitor.samples", nil, &resetBoot); code != http.StatusOK {
		t.Fatalf("post-reset baseline GET = %d", code)
	}
	if resetBoot.Cursor == boot.Cursor {
		t.Fatalf("post-reset cursor did not change: %q", resetBoot.Cursor)
	}
}
