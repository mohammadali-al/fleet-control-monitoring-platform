import assert from 'node:assert/strict';
import test from 'node:test';
import { createLiveStore } from './liveStore.js';
import { describeLiveKey, readLiveSnapshot } from './liveWire.js';
import { mergeMonitorArrivals, retainedExtent, liveViewport, freezeLiveView, panLiveViewport } from './monitorChart.js';
import {
  RETENTION_MS,
  addUnresolvedGap,
  coverInterval,
  createMonitorLiveController,
  parseMonitorCursorAt,
  pruneExpiredGaps,
  registerMonitorAdapters,
} from './monitorLive.js';

const EPOCH_A = 'a'.repeat(32);
const EPOCH_B = 'b'.repeat(32);
const EPOCH_C = 'c'.repeat(32);

function makeCursor(epoch, seq, atMs) {
  return `${epoch}-${seq}-${BigInt(Math.trunc(atMs)) * 1_000_000n}`;
}

function makePoint(id, atMs, ms = 12, historyKey = '198.51.100.1|') {
  return {
    agent: 'mon1',
    target: 't1',
    history_key: historyKey,
    type: 'icmp',
    id,
    t: new Date(atMs).toISOString(),
    ms,
    ok: true,
  };
}

function createHarness() {
  let nowMs = 1_700_000_000_000;
  let id = 0;
  const timers = new Map();
  const requests = [];
  const sent = [];
  const adapters = {};
  registerMonitorAdapters(adapters);
  const samplesDesc = describeLiveKey('monitor.samples', undefined, adapters);
  const resultsDesc = describeLiveKey('results', { scope: 'report' }, adapters);

  // Fragments of URLs whose requests must NOT auto-resolve when aborted, so a
  // test can deliver a late successful reply after a reset to exercise fencing.
  const heldAbortFragments = [];
  function enqueueRequest(url, options) {
    return new Promise((resolve) => {
      const entry = {
        url: new URL(url, 'http://fixture'),
        options,
        resolved: false,
        resolve(val) {
          if (entry.resolved) return;
          entry.resolved = true;
          resolve(val);
        },
      };
      requests.push(entry);
      const held = heldAbortFragments.some((frag) => url.includes(frag));
      options?.signal?.addEventListener('abort', () => {
        entry.aborted = true;
        if (!held) entry.resolve({ ok: false, status: 0, data: { error: 'aborted' } });
      }, { once: true });
    });
  }

  const store = createLiveStore({
    request: enqueueRequest,
    now: () => nowMs,
    random: () => 0.5,
    setTimer(fn, delay) {
      const key = ++id;
      timers.set(key, { fn, due: nowMs + delay });
      return key;
    },
    clearTimer: (key) => timers.delete(key),
    isVisible: () => true,
  });
  store.start();

  let seriesMap = {};
  let gap = false;
  let firstPaints = 0;
  let legacyOverlays = [];

  const controller = createMonitorLiveController({
    readOlder(cursor, signal) {
      return readLiveSnapshot(
        enqueueRequest,
        { stream: 'monitor.samples', kind: 'append', scope: `older:${cursor}` },
        { after: '', controller: { signal } }
      );
    },
    readLegacyFull(signal) {
      return enqueueRequest('/api/monitor/live?window=600', { signal });
    },
    resolveHistory: (baseline) => store.resolveHistory(samplesDesc, baseline),
    serverNow: () => nowMs,
    anchorClock: () => {},
    onPoints(points, backfilling) {
      seriesMap = mergeMonitorArrivals(seriesMap, points, nowMs - RETENTION_MS, backfilling);
    },
    onLegacyOverlay(full) {
      legacyOverlays.push(full);
    },
    onFirstPaint: () => { firstPaints++; },
    onGapChange: (next) => { gap = next; },
    setTimer(fn, delay) {
      const key = ++id;
      timers.set(key, { fn, due: nowMs + delay });
      return key;
    },
    clearTimer: (key) => timers.delete(key),
  });

  const flush = () => new Promise((resolve) => setImmediate(resolve));

  async function advance(ms) {
    const end = nowMs + ms;
    for (let count = 0; ; count++) {
      const [key, timer] = [...timers.entries()].sort((a, b) => a[1].due - b[1].due)[0] ?? [];
      if (!timer || timer.due > end) break;
      assert.ok(count < 500, 'timer loop guard');
      nowMs = timer.due;
      timers.delete(key);
      timer.fn();
      await flush();
    }
    nowMs = end;
  }

  function connectSocket(streams = { 'monitor.samples': 'append', results: 'append' }) {
    const connID = ++id;
    store.connect(connID, (msg) => { sent.push(msg); return true; }, () => {});
    store.onMessage(connID, streams === null
      ? { type: 'hello' }
      : { type: 'hello', live: { version: 1, streams, session: 'op-1', heartbeat_ms: 30_000 } });
    return {
      ready(revision, epoch = EPOCH_A, extras = {}, stream) {
        const sub = stream
          ? sent.findLast((m) => m.type === 'live_subscribe' && m.stream === stream)
          : sent.findLast((m) => m.type === 'live_subscribe');
        const head = { id: sub.id, epoch, revision };
        store.onMessage(connID, { type: 'live_ready', ...head, ...extras });
        return head;
      },
      heartbeat(heads) {
        store.onMessage(connID, { type: 'live_heartbeat', heads });
      },
      patch(head, base, items, cursor) {
        store.onMessage(connID, {
          type: 'live_patch', ...head, base_revision: base, revision: base + 1,
          append: items, cursor,
        });
      },
      reset(head, reason) {
        store.onMessage(connID, { type: 'live_reset', id: head.id, reason });
      },
    };
  }

  function resolveSnapshot(req, { epoch = EPOCH_A, revision = 1, items, cursor, after = '', page, next, etag }) {
    req.resolve({
      ok: true,
      status: 200,
      session: 'op-1',
      etag: etag ?? `"${epoch}-${revision}"`,
      data: {
        epoch, revision, items, cursor, after,
        ...(page ? { page } : {}),
        ...(next !== undefined ? { next } : {}),
      },
    });
  }

  function sync() {
    controller.ingestSamples(store.getSnapshot(samplesDesc), true);
  }

  function liveError() {
    const sampleState = store.getSnapshot(samplesDesc);
    if (gap || sampleState.error === 'history_expired') {
      return 'Some older readings are unavailable. The chart retains the readings it recovered.';
    }
    if (sampleState.status === 'stale') {
      return 'Live data is reconnecting. Showing the last received data.';
    }
    return '';
  }

  return {
    store, controller, samplesDesc, resultsDesc, requests, sent, flush, advance,
    connectSocket, resolveSnapshot, sync, liveError,
    holdAbort: (frag) => heldAbortFragments.push(frag),
    get now() { return nowMs; },
    set now(v) { nowMs = v; },
    get seriesMap() { return seriesMap; },
    get points() { return seriesMap['mon1\u0000t1']?.points ?? []; },
    get gap() { return gap; },
    get firstPaints() { return firstPaints; },
    get legacyOverlays() { return legacyOverlays; },
  };
}

test('interval gap helpers cover, merge, and prune accurately', () => {
  let gaps = addUnresolvedGap([], 100, 200);
  gaps = addUnresolvedGap(gaps, 150, 300);
  assert.deepEqual(gaps, [{ from: 100, to: 300 }]);
  gaps = coverInterval(gaps, 120, 220);
  assert.deepEqual(gaps, [{ from: 100, to: 120 }, { from: 220, to: 300 }]);
  gaps = pruneExpiredGaps(gaps, 150);
  assert.deepEqual(gaps, [{ from: 220, to: 300 }]);
  assert.equal(parseMonitorCursorAt(makeCursor(EPOCH_A, 5, 1_700_000_000_123)), 1_700_000_000_123);
});

test('healthy 600 s fixture paints 60 s, backfills 540 s, supports 60 s/10 min windows, and avoids repeat reads', async () => {
  const h = createHarness();
  const socket = h.connectSocket();
  h.store.subscribe(h.samplesDesc, h.sync);
  const head = socket.ready(1);
  await h.flush();

  const t0 = h.now;
  const bootCursor = makeCursor(EPOCH_A, 10, t0);
  const bootPoints = [makePoint('p-59', t0 - 59_000), makePoint('p-1', t0 - 1_000)];
  assert.equal(h.requests[0].url.pathname, '/api/live/monitor.samples');
  h.resolveSnapshot(h.requests[0], {
    revision: 1,
    cursor: bootCursor,
    items: [{
      key: bootCursor,
      value: {
        now: new Date(t0).toISOString(),
        server_now: new Date(t0).toISOString(),
        from: new Date(t0 - 60_000).toISOString(),
        to: new Date(t0).toISOString(),
        covered_from: new Date(t0 - 60_000).toISOString(),
        points: bootPoints,
      },
    }],
  });
  await h.flush();

  assert.equal(h.firstPaints, 1);
  assert.equal(h.points.length, 2);
  assert.equal(h.requests.length, 2);
  assert.equal(h.requests[1].url.searchParams.get('scope'), `older:${bootCursor}`);

  // Push advances cursor while older backfill is in flight; same display ms distinct IDs preserved.
  await h.advance(1_000);
  const t1 = h.now;
  const pushCursor = makeCursor(EPOCH_A, 12, t1);
  socket.patch(head, 1, [{
    key: pushCursor,
    value: {
      now: new Date(t1).toISOString(),
      points: [makePoint('p-live-a', t1, 10), makePoint('p-live-b', t1, 15)],
    },
  }], pushCursor);
  await h.flush();
  assert.equal(h.points.length, 4);

  // Older backfill resolves with 540 s points + duplicate overlap at seam -> deduped by ID.
  h.resolveSnapshot(h.requests[1], {
    revision: 0,
    cursor: bootCursor,
    items: [{
      key: bootCursor,
      value: {
        now: new Date(t0).toISOString(),
        server_now: new Date(t1).toISOString(),
        from: new Date(t0 - 600_000).toISOString(),
        to: new Date(t0 - 60_000).toISOString(),
        covered_from: new Date(t0 - 600_000).toISOString(),
        points: [
          makePoint('p-500', t0 - 500_000, 11, 'older-stale-key'),
          makePoint('p-100', t0 - 100_000, 12),
          makePoint('p-59', t0 - 59_000, 999), // duplicate ID must keep existing
        ],
      },
    }],
  });
  await h.flush();

  assert.equal(h.points.length, 6);
  assert.equal(h.seriesMap['mon1\u0000t1'].history_key, '198.51.100.1|');
  assert.equal(h.points.find((p) => p.id === 'p-59').ms, 12);
  assert.equal(h.liveError(), '');

  // Check 60 s and 10 min viewport/extent counts agree; pause/pan continue working.
  const extent = retainedExtent(h.seriesMap, '198.51.100.1|', t1 - 600_000);
  assert.equal(extent.earliest, t0 - 500_000);
  const v60 = liveViewport({ now: t1, earliest: extent.earliest, windowSec: 60, following: true, viewMax: null });
  const v600 = liveViewport({ now: t1, earliest: extent.earliest, windowSec: 600, following: true, viewMax: null });
  assert.equal(h.points.filter((p) => p.t >= v60.xMin && p.t <= v60.xMax).length, 4);
  assert.equal(h.points.filter((p) => p.t >= v600.xMin && p.t <= v600.xMax).length, 6);
  const frozen = freezeLiveView(h.seriesMap, { commands: [], intervals: [] }, t1);
  assert.equal(frozen.series['mon1\u0000t1'].points.length, 6);
  assert.equal(panLiveViewport({ now: t1, earliest: extent.earliest, windowSec: 60, following: true, viewMax: null }, -30_000, 600).following, false);

  // Steady-state safety refresh makes no repeated older: requests.
  await h.advance(35_000);
  assert.equal(h.requests.filter((r) => r.url.searchParams.get('scope')?.startsWith('older:')).length, 1);
  h.controller.destroy();
  h.store.stop();
});

test('cold start empty band raises no warning and progressive arrivals fill window', async () => {
  const h = createHarness();
  const socket = h.connectSocket();
  h.store.subscribe(h.samplesDesc, h.sync);
  const head = socket.ready(1);
  await h.flush();

  const t0 = h.now;
  const c0 = makeCursor(EPOCH_A, 0, t0);
  h.resolveSnapshot(h.requests[0], {
    cursor: c0,
    items: [{
      key: c0,
      value: {
        now: new Date(t0).toISOString(),
        from: new Date(t0 - 60_000).toISOString(),
        to: new Date(t0).toISOString(),
        covered_from: new Date(t0 - 60_000).toISOString(),
        points: [],
      },
    }],
  });
  await h.flush();
  h.resolveSnapshot(h.requests[1], {
    revision: 0,
    cursor: c0,
    items: [{
      key: c0,
      value: {
        now: new Date(t0).toISOString(),
        from: new Date(t0 - 600_000).toISOString(),
        to: new Date(t0 - 60_000).toISOString(),
        covered_from: new Date(t0 - 600_000).toISOString(),
        points: [],
      },
    }],
  });
  await h.flush();

  assert.equal(h.points.length, 0);
  assert.equal(h.gap, false);
  assert.equal(h.liveError(), '');

  const t1 = t0 + 2_000;
  await h.advance(2_000);
  const c1 = makeCursor(EPOCH_A, 1, t1);
  socket.patch(head, 1, [{
    key: c1,
    value: { now: new Date(t1).toISOString(), points: [makePoint('p-1', t1)] },
  }], c1);
  await h.flush();
  assert.equal(h.points.length, 1);
  assert.equal(h.liveError(), '');
  h.controller.destroy();
  h.store.stop();
});

test('transient failure, timeout, and failed multi-page cut retry and recover while pushes advance', async () => {
  const h = createHarness();
  const socket = h.connectSocket();
  h.store.subscribe(h.samplesDesc, h.sync);
  const head = socket.ready(1);
  await h.flush();

  const t0 = h.now;
  const c0 = makeCursor(EPOCH_A, 1, t0);
  h.resolveSnapshot(h.requests[0], {
    cursor: c0,
    items: [{
      key: c0,
      value: {
        now: new Date(t0).toISOString(),
        from: new Date(t0 - 60_000).toISOString(),
        to: new Date(t0).toISOString(),
        covered_from: new Date(t0 - 60_000).toISOString(),
        points: [makePoint('p-0', t0 - 10_000)],
      },
    }],
  });
  await h.flush();

  // Attempt 1 (requests[1]) fails transiently with 503.
  h.requests[1].resolve({ ok: false, status: 503, data: { error: 'source_unavailable' } });
  await h.flush();
  assert.equal(h.liveError(), ''); // still within retry budget, no premature warning flicker

  // Push advances cursor while retry backoff runs.
  await h.advance(500);
  const c1 = makeCursor(EPOCH_A, 2, h.now);
  socket.patch(head, 1, [{
    key: c1,
    value: { now: new Date(h.now).toISOString(), points: [makePoint('p-push', h.now)] },
  }], c1);
  await h.advance(500);

  // Attempt 2 (requests[2]) times out at 20 s.
  assert.equal(h.requests.length, 3);
  await h.advance(20_000);
  assert.equal(h.requests[2].options.signal.aborted, true);

  // Advance 2 s backoff -> Attempt 3 (requests[3]) starts multi-page response; page 2 fails 409!
  await h.advance(2_000);
  const olderReqs = () => h.requests.filter((r) => r.url.searchParams.get('scope') === `older:${c0}`);
  assert.equal(olderReqs().length, 3);
  h.resolveSnapshot(olderReqs()[2], {
    revision: 0,
    cursor: c0,
    page: 'pg1',
    next: 1,
    items: [{
      key: makeCursor(EPOCH_A, 0, t0),
      value: {
        now: new Date(t0).toISOString(),
        from: new Date(t0 - 600_000).toISOString(),
        to: new Date(t0 - 60_000).toISOString(),
        covered_from: new Date(t0 - 600_000).toISOString(),
        points: [makePoint('p-old-1', t0 - 400_000)],
      },
    }],
  });
  await h.flush();
  assert.equal(olderReqs().length, 4);
  assert.equal(olderReqs()[3].url.searchParams.get('page'), 'pg1');
  olderReqs()[3].resolve({ ok: false, status: 409, data: { error: 'snapshot_expired' } });
  await h.flush();

  // Advance 4 s backoff -> Attempt 4 succeeds across 2 pages!
  await h.advance(4_000);
  assert.equal(olderReqs().length, 5);
  h.resolveSnapshot(olderReqs()[4], {
    revision: 0,
    cursor: c0,
    page: 'pg2',
    next: 1,
    items: [{
      key: makeCursor(EPOCH_A, 0, t0),
      value: {
        now: new Date(t0).toISOString(),
        from: new Date(t0 - 600_000).toISOString(),
        to: new Date(t0 - 60_000).toISOString(),
        covered_from: new Date(t0 - 600_000).toISOString(),
        points: [makePoint('p-old-1', t0 - 400_000)],
      },
    }],
  });
  await h.flush();
  assert.equal(olderReqs().length, 6);
  h.resolveSnapshot(olderReqs()[5], {
    revision: 0,
    cursor: c0,
    items: [{
      key: c0,
      value: {
        now: new Date(t0).toISOString(),
        server_now: new Date(h.now).toISOString(),
        from: new Date(t0 - 600_000).toISOString(),
        to: new Date(t0 - 60_000).toISOString(),
        covered_from: new Date(t0 - 600_000).toISOString(),
        points: [makePoint('p-old-2', t0 - 200_000)],
      },
    }],
  });
  await h.flush();

  assert.equal(h.points.length, 4);
  assert.equal(h.gap, false);
  assert.equal(h.liveError(), '');
  h.controller.destroy();
  h.store.stop();
});

test('history resets: in-flight + late-reply fencing, unverified vs confirmed loss, replay, and aging out', async () => {
  const h = createHarness();
  const socket = h.connectSocket();
  h.store.subscribe(h.samplesDesc, h.sync);
  h.store.subscribe(h.resultsDesc, () => {});
  const head1 = socket.ready(1, EPOCH_A, {}, 'monitor.samples');
  const headRes1 = socket.ready(1, EPOCH_A, {}, 'results');
  await h.flush();

  // Baseline 1 on samples + a baseline on the unrelated append stream 'results'.
  const t0 = h.now;
  const c1 = makeCursor(EPOCH_A, 1, t0);
  // Hold the pre-reset older read so an aborted read can still deliver a LATE reply.
  h.holdAbort(`older:${c1}`);
  const reqSamples1 = h.requests.find((r) => r.url.pathname === '/api/live/monitor.samples');
  const reqResults1 = h.requests.find((r) => r.url.pathname === '/api/live/results');
  h.resolveSnapshot(reqSamples1, {
    epoch: EPOCH_A,
    revision: 1,
    cursor: c1,
    items: [{
      key: c1,
      value: {
        now: new Date(t0).toISOString(),
        from: new Date(t0 - 60_000).toISOString(),
        to: new Date(t0).toISOString(),
        covered_from: new Date(t0 - 60_000).toISOString(),
        started: new Date(t0 - 600_000).toISOString(), // long-running Series: no reset gap here
        points: [makePoint('p-b1', t0 - 10_000)],
      },
    }],
  });
  h.resolveSnapshot(reqResults1, { epoch: EPOCH_A, revision: 1, cursor: 'r1', items: [{ key: 'r1', value: { ok: true } }] });
  await h.flush();

  const olderReq1 = h.requests.find((r) => r.url.searchParams.get('scope') === `older:${c1}`);
  assert.ok(olderReq1);
  assert.notEqual(olderReq1.aborted, true);

  // Reset #1 arrives while older:c1 is still in flight.
  await h.advance(5_000);
  const tReset1 = h.now;
  socket.reset(head1, 'history_expired');
  socket.reset(headRes1, 'history_expired');
  await h.flush();
  // The reset was observed through the store's history_expired error and fenced
  // immediately: olderReq1 is aborted before the replacement baseline arrives.
  assert.equal(olderReq1.aborted, true);

  await h.advance(1_000);
  socket.ready(1, EPOCH_B, {}, 'monitor.samples');
  socket.ready(1, EPOCH_B, {}, 'results');
  await h.flush();

  const afterSamples1 = h.requests.findLast((r) => r.url.pathname === '/api/live/monitor.samples' && r.url.searchParams.get('after') === c1);
  const afterResults1 = h.requests.findLast((r) => r.url.pathname === '/api/live/results' && r.url.searchParams.get('after') === 'r1');
  afterSamples1.resolve({ ok: false, status: 410, data: { error: 'history_expired' } });
  afterResults1.resolve({ ok: false, status: 410, data: { error: 'history_expired' } });
  await h.flush();

  assert.equal(h.store.getSnapshot(h.samplesDesc).status, 'stale');
  assert.equal(h.store.getSnapshot(h.samplesDesc).error, 'history_expired');

  // Baseline 2 is store-backed: its coverage before b2Started is UNVERIFIED, so
  // the recovery clears cleanly with no persistent warning (issue 3).
  const c2at = tReset1 + 1_000;
  const c2 = makeCursor(EPOCH_B, 5, c2at);
  const b2Started = tReset1 - 30_000;
  const baseSamples2 = h.requests.findLast((r) => r.url.pathname === '/api/live/monitor.samples' && !r.url.searchParams.has('after') && !r.url.searchParams.has('scope'));
  const baseResults2 = h.requests.findLast((r) => r.url.pathname === '/api/live/results' && !r.url.searchParams.has('after'));
  h.resolveSnapshot(baseSamples2, {
    epoch: EPOCH_B,
    revision: 1,
    cursor: c2,
    items: [{
      key: c2,
      value: {
        now: new Date(c2at).toISOString(),
        from: new Date(tReset1 - 59_000).toISOString(),
        to: new Date(c2at).toISOString(),
        covered_from: new Date(b2Started).toISOString(),
        started: new Date(b2Started).toISOString(),
        incomplete: true,
        unverified: true,
        loss: 'before_series_start',
        points: [makePoint('p-b2', tReset1 - 5_000)],
      },
    }],
  });
  h.resolveSnapshot(baseResults2, { epoch: EPOCH_B, revision: 1, cursor: 'r2', items: [{ key: 'r2', value: { ok: true } }] });
  await h.flush();

  const olderReq2 = h.requests.findLast((r) => r.url.searchParams.get('scope') === `older:${c2}`);
  assert.ok(olderReq2);
  h.resolveSnapshot(olderReq2, {
    epoch: EPOCH_B,
    revision: 0,
    cursor: c2,
    items: [{
      key: c2,
      value: {
        now: new Date(c2at).toISOString(),
        from: new Date(c2at - 600_000).toISOString(),
        to: new Date(c2at - 60_000).toISOString(),
        covered_from: new Date(b2Started).toISOString(),
        started: new Date(b2Started).toISOString(),
        incomplete: true,
        unverified: true,
        loss: 'before_series_start',
        points: [makePoint('p-gap-repaired', c2at - 120_000)], // within [c2at-600s, c2at-60s)
      },
    }],
  });
  await h.flush();

  // Monitor status & error clear cleanly; the unrelated 'results' stream keeps
  // its own stale/history_expired contract (scoped clear only).
  assert.equal(h.store.getSnapshot(h.samplesDesc).status, 'ready');
  assert.equal(h.store.getSnapshot(h.samplesDesc).error, null);
  assert.equal(h.liveError(), '');
  assert.equal(h.points.length, 3);
  assert.equal(h.store.getSnapshot(h.resultsDesc).status, 'stale');
  assert.equal(h.store.getSnapshot(h.resultsDesc).error, 'history_expired');
  h.store.resolveHistory(h.resultsDesc, 1);
  assert.equal(h.store.getSnapshot(h.resultsDesc).error, 'history_expired');

  // The held pre-reset older read now resolves LATE with a success: it must be
  // fenced and must not add its point or reopen the warning.
  olderReq1.resolve({
    ok: true,
    status: 200,
    session: 'op-1',
    etag: `"${EPOCH_A}-0"`,
    data: {
      epoch: EPOCH_A,
      revision: 0,
      cursor: c1,
      after: '',
      items: [{
        key: c1,
        value: {
          now: new Date(t0).toISOString(),
          from: new Date(t0 - 600_000).toISOString(),
          to: new Date(t0 - 60_000).toISOString(),
          covered_from: new Date(t0 - 600_000).toISOString(),
          points: [makePoint('p-stale-late', t0 - 300_000)],
        },
      }],
    },
  });
  await h.flush();
  assert.ok(!h.points.some((p) => p.id === 'p-stale-late'));
  assert.equal(h.points.length, 3);
  assert.equal(h.store.getSnapshot(h.samplesDesc).status, 'ready');

  // Reconnect with WS replay_from + late arrival preserves points without duplicating.
  const connReplay = h.connectSocket();
  const head2b = connReplay.ready(1, EPOCH_B, { replay_from: 1 }, 'monitor.samples');
  connReplay.ready(1, EPOCH_B, { replay_from: 1 }, 'results');
  const tLate = h.now + 2_000;
  await h.advance(2_000);
  const c2b = makeCursor(EPOCH_B, 6, tLate);
  connReplay.patch(head2b, 1, [{
    key: c2b,
    value: {
      now: new Date(tLate).toISOString(),
      points: [
        makePoint('p-b2', tReset1 - 5_000), // overlap, deduped by ID
        makePoint('p-late', t0 - 150_000),  // late arrival within retention
      ],
    },
  }], c2b);
  await h.flush();
  assert.equal(h.points.length, 4);
  assert.equal(h.store.getSnapshot(h.samplesDesc).status, 'ready');

  // Reset #2 -> Baseline 3 is a fresh Series with NO durable store, so the span
  // between the previous coverage and the new Series start is a CONFIRMED reset
  // loss: it warns, survives the new Series' complete empty reads (started-clamp),
  // and only clears once it ages out past retention (issue 1).
  await h.advance(10_000);
  const tReset2 = h.now;
  const resetGapStart = tLate; // previous baseline's last covered reading
  connReplay.reset(head2b, 'history_expired');
  await h.advance(1_000);
  connReplay.ready(1, EPOCH_C, {}, 'monitor.samples');
  await h.flush();
  const afterSamples2 = h.requests.findLast((r) => r.url.pathname === '/api/live/monitor.samples' && r.url.searchParams.get('after') === c2b);
  afterSamples2.resolve({ ok: false, status: 410, data: { error: 'history_expired' } });
  await h.flush();

  const c3at = tReset2 + 1_000;
  const c3 = makeCursor(EPOCH_C, 2, c3at);
  const b3Started = tReset2; // fresh Series started at the reset
  const baseSamples3 = h.requests.findLast((r) => r.url.pathname === '/api/live/monitor.samples' && !r.url.searchParams.has('after') && !r.url.searchParams.has('scope'));
  h.resolveSnapshot(baseSamples3, {
    epoch: EPOCH_C,
    revision: 1,
    cursor: c3,
    items: [{
      key: c3,
      value: {
        now: new Date(c3at).toISOString(),
        from: new Date(c3at - 60_000).toISOString(),
        to: new Date(c3at).toISOString(),
        covered_from: new Date(b3Started).toISOString(),
        started: new Date(b3Started).toISOString(),
        points: [makePoint('p-b3', tReset2 - 500)],
      },
    }],
  });
  await h.flush();
  const olderReq3 = h.requests.findLast((r) => r.url.searchParams.get('scope') === `older:${c3}`);
  h.resolveSnapshot(olderReq3, {
    epoch: EPOCH_C,
    revision: 0,
    cursor: c3,
    items: [{
      key: c3,
      value: {
        now: new Date(c3at).toISOString(),
        from: new Date(c3at - 600_000).toISOString(),
        to: new Date(c3at - 60_000).toISOString(),
        covered_from: new Date(b3Started).toISOString(),
        started: new Date(b3Started).toISOString(),
        points: [],
      },
    }],
  });
  await h.flush();

  // Confirmed reset gap [resetGapStart, b3Started) is reported, and the retained
  // readings recovered earlier are kept.
  assert.equal(h.gap, true);
  assert.ok(h.liveError().includes('Some older readings are unavailable'));
  assert.ok(h.points.some((p) => p.id === 'p-gap-repaired'));
  assert.ok(h.points.some((p) => p.id === 'p-b3'));
  const st = h.controller.state();
  assert.ok(st.gaps.some((g) => g.from <= resetGapStart && g.to >= b3Started - 1));

  // Advance until the reset gap ages out past 600 s retention -> warning clears.
  const head3 = { id: h.sent.findLast((m) => m.type === 'live_subscribe' && m.stream === 'monitor.samples').id, epoch: EPOCH_C, revision: 1 };
  const headRes3 = { id: h.sent.findLast((m) => m.type === 'live_subscribe' && m.stream === 'results').id, epoch: EPOCH_B, revision: 1 };
  const remainingMs = b3Started + RETENTION_MS - h.now + 2_000;
  for (let elapsed = 0; elapsed < remainingMs; elapsed += 10_000) {
    const chunk = Math.min(10_000, remainingMs - elapsed);
    await h.advance(chunk);
    connReplay.heartbeat([head3, headRes3]);
    for (const req of h.requests) {
      if (!req.resolved) {
        req.resolve({ ok: false, status: 304, session: 'op-1' });
      }
    }
    await h.flush();
  }
  h.controller.tick();
  assert.equal(h.gap, false);
  assert.equal(h.store.getSnapshot(h.samplesDesc).status, 'ready');
  assert.equal(h.store.getSnapshot(h.samplesDesc).error, null);
  assert.equal(h.liveError(), '');

  h.controller.destroy();
  h.store.stop();
});

test('older-band 410 re-anchors to pushed cursor and retries remain bounded on persistent failure', async () => {
  const h = createHarness();
  const socket = h.connectSocket();
  h.store.subscribe(h.samplesDesc, h.sync);
  const head = socket.ready(1);
  await h.flush();

  const t0 = h.now;
  const c0 = makeCursor(EPOCH_A, 1, t0);
  h.resolveSnapshot(h.requests[0], {
    cursor: c0,
    items: [{
      key: c0,
      value: {
        now: new Date(t0).toISOString(),
        from: new Date(t0 - 60_000).toISOString(),
        to: new Date(t0).toISOString(),
        covered_from: new Date(t0 - 60_000).toISOString(),
        points: [makePoint('p-0', t0 - 5_000)],
      },
    }],
  });
  await h.flush();

  // Push advances latestCursor to c1 before older:c0 gets 410.
  await h.advance(10_000);
  const t1 = h.now;
  const c1 = makeCursor(EPOCH_A, 2, t1);
  socket.patch(head, 1, [{
    key: c1,
    value: { now: new Date(t1).toISOString(), points: [makePoint('p-1', t1)] },
  }], c1);
  await h.flush();

  h.requests[1].resolve({ ok: false, status: 410, data: { error: 'history_expired' } });
  await h.flush();

  // Re-anchored automatically to c1!
  assert.equal(h.requests.length, 3);
  assert.equal(h.requests[2].url.searchParams.get('scope'), `older:${c1}`);
  h.resolveSnapshot(h.requests[2], {
    revision: 0,
    cursor: c1,
    items: [{
      key: c1,
      value: {
        now: new Date(t1).toISOString(),
        from: new Date(t1 - 600_000).toISOString(),
        to: new Date(t1 - 60_000).toISOString(),
        covered_from: new Date(t1 - 600_000).toISOString(),
        points: [makePoint('p-old', t0 - 200_000)],
      },
    }],
  });
  await h.flush();
  assert.equal(h.gap, false);
  assert.equal(h.points.length, 3);
  h.controller.destroy();
  h.store.stop();

  // Bounded retry exhaustion on persistent 503.
  const h2 = createHarness();
  h2.connectSocket();
  h2.store.subscribe(h2.samplesDesc, h2.sync);
  h2.store.onMessage(1, { type: 'live_ready', id: h2.sent.findLast((m) => m.type === 'live_subscribe').id, epoch: EPOCH_A, revision: 1 });
  await h2.flush();
  const cStart = makeCursor(EPOCH_A, 1, h2.now);
  h2.resolveSnapshot(h2.requests[0], {
    cursor: cStart,
    items: [{
      key: cStart,
      value: {
        now: new Date(h2.now).toISOString(),
        from: new Date(h2.now - 60_000).toISOString(),
        to: new Date(h2.now).toISOString(),
        covered_from: new Date(h2.now - 60_000).toISOString(),
        points: [],
      },
    }],
  });
  await h2.flush();
  for (let i = 1; i <= 4; i++) {
    const req = h2.requests[i];
    assert.ok(req, `expected attempt ${i}`);
    req.resolve({ ok: false, status: 503, data: { error: 'source_unavailable' } });
    await h2.flush();
    await h2.advance(5_000);
  }
  assert.equal(h2.requests.filter((r) => r.url.searchParams.get('scope') === `older:${cStart}`).length, 4); // bounded 1 initial + 3 retries, no runaway loop
  // A purely transient transport failure (no expiry) is unverified, not a
  // confirmed loss: it must NOT raise the persistent older-readings warning.
  assert.equal(h2.gap, false);
  assert.equal(h2.liveError(), '');
  h2.controller.destroy();
  h2.store.stop();
});

test('per-topic old-server fallback recovers legacy overlays and legacy samples without duplication', async () => {
  const h = createHarness();
  const t0 = h.now;
  h.controller.ingestSamples({ data: undefined, status: 'unavailable', error: 'unsupported_stream' }, true);
  h.controller.ingestLegacy({
    live: true,
    legacySamples: true,
    legacyOverlays: true,
    legacyData: {
      now: new Date(t0).toISOString(),
      window_sec: 70,
      series: [{ agent: 'mon1', target: 't1', type: 'icmp', points: [makePoint('l-1', t0 - 10_000)] }],
      commands: [],
      intervals: [],
    },
  });
  await h.flush();
  assert.equal(h.requests.length, 1);
  assert.equal(h.requests[0].url.pathname, '/api/monitor/live');
  h.requests[0].resolve({
    ok: true,
    status: 200,
    data: {
      now: new Date(t0).toISOString(),
      window_sec: 600,
      series: [{
        agent: 'mon1',
        target: 't1',
        type: 'icmp',
        points: [
          makePoint('l-old', t0 - 300_000),
          makePoint('l-dup-tail', t0 - 50_000), // >= boundary (t0 - 70s), filtered out
        ],
      }],
      commands: [{ session: 's1', machine: 'w1', command: 'echo', start: new Date(t0 - 200_000).toISOString() }],
      intervals: [],
    },
  });
  await h.flush();
  assert.equal(h.legacyOverlays.length, 1);
  assert.equal(h.gap, false);
  // Only l-old (< boundary) was added via onPoints from legacy full read.
  assert.deepEqual(h.points.map((p) => p.id), ['l-old']);
  h.controller.destroy();
  h.store.stop();
});

test('returning to Live after cache eviction re-anchors a lower-numbered baseline and backfills', async () => {
  const h = createHarness();
  const t0 = h.now;
  const cA = makeCursor(EPOCH_A, 20, t0);
  // The prior Live session had advanced to a high baseline number (e.g. after
  // several resets). Feed that state directly to the controller and complete
  // its backfill so coverage is settled.
  h.controller.ingestSamples({
    status: 'ready',
    error: null,
    data: {
      baseline: 3,
      baselineCursor: cA,
      cursor: cA,
      historyLost: false,
      items: [[cA, {
        now: new Date(t0).toISOString(),
        from: new Date(t0 - 60_000).toISOString(),
        to: new Date(t0).toISOString(),
        covered_from: new Date(t0 - 60_000).toISOString(),
        started: new Date(t0 - 600_000).toISOString(),
        points: [makePoint('p-a', t0 - 5_000)],
      }]],
    },
  }, true);
  await h.flush();
  const olderA = h.requests.find((r) => r.url.searchParams.get('scope') === `older:${cA}`);
  assert.ok(olderA, 'first baseline issues an older read');
  h.resolveSnapshot(olderA, {
    epoch: EPOCH_A,
    revision: 0,
    cursor: cA,
    items: [{
      key: cA,
      value: {
        now: new Date(t0).toISOString(),
        from: new Date(t0 - 600_000).toISOString(),
        to: new Date(t0 - 60_000).toISOString(),
        covered_from: new Date(t0 - 600_000).toISOString(),
        started: new Date(t0 - 600_000).toISOString(),
        points: [makePoint('p-a-old', t0 - 200_000)],
      },
    }],
  });
  await h.flush();
  assert.equal(h.gap, false);
  assert.equal(h.controller.state().coveredBaseline, 3);

  // The store entry is evicted after 120 s away and recreated on return: the
  // baseline number drops to 1 with a fresh cursor. Detection must be by
  // identity, not a numeric increase, so backfill is NOT skipped (issue 2).
  await h.advance(4_000);
  const t1 = h.now;
  const cB = makeCursor(EPOCH_A, 1, t1);
  h.controller.ingestSamples({
    status: 'ready',
    error: null,
    data: {
      baseline: 1,
      baselineCursor: cB,
      cursor: cB,
      historyLost: false,
      items: [[cB, {
        now: new Date(t1).toISOString(),
        from: new Date(t1 - 60_000).toISOString(),
        to: new Date(t1).toISOString(),
        covered_from: new Date(t1 - 60_000).toISOString(),
        started: new Date(t0 - 600_000).toISOString(),
        points: [makePoint('p-b', t1 - 3_000)],
      }]],
    },
  }, true);
  await h.flush();
  assert.equal(h.controller.state().activeBaseline, 1);
  assert.equal(h.controller.state().coveredBaseline, 0, 're-anchor resets coverage');
  const olderB = h.requests.findLast((r) => r.url.searchParams.get('scope') === `older:${cB}`);
  assert.ok(olderB && olderB !== olderA, 'return to Live re-issues an older read for the new cursor');
  h.resolveSnapshot(olderB, {
    epoch: EPOCH_A,
    revision: 0,
    cursor: cB,
    items: [{
      key: cB,
      value: {
        now: new Date(t1).toISOString(),
        from: new Date(t1 - 600_000).toISOString(),
        to: new Date(t1 - 60_000).toISOString(),
        covered_from: new Date(t1 - 600_000).toISOString(),
        started: new Date(t0 - 600_000).toISOString(),
        points: [makePoint('p-b-old', t1 - 250_000)],
      },
    }],
  });
  await h.flush();
  assert.equal(h.controller.state().coveredBaseline, 1);
  assert.equal(h.gap, false);
  // Points retained across the eviction plus both backfills.
  assert.ok(h.points.some((p) => p.id === 'p-a'));
  assert.ok(h.points.some((p) => p.id === 'p-b-old'));
  h.controller.destroy();
  h.store.stop();
});

test('a reset after the older-band backfill completed does not flash healthy before the replacement baseline recovers', async () => {
  const h = createHarness();
  const socket = h.connectSocket();
  h.store.subscribe(h.samplesDesc, h.sync);
  const head = socket.ready(1);
  await h.flush();

  const t0 = h.now;
  const c1 = makeCursor(EPOCH_A, 1, t0);
  h.resolveSnapshot(h.requests[0], {
    revision: 1,
    cursor: c1,
    items: [{
      key: c1,
      value: {
        now: new Date(t0).toISOString(),
        from: new Date(t0 - 60_000).toISOString(),
        to: new Date(t0).toISOString(),
        covered_from: new Date(t0 - 60_000).toISOString(),
        started: new Date(t0 - 600_000).toISOString(),
        points: [makePoint('p-b1', t0 - 10_000)],
      },
    }],
  });
  await h.flush();
  // Baseline 1's older-band backfill completes cleanly first: coveredBaseline=1, gaps=[].
  const older1 = h.requests.find((r) => r.url.searchParams.get('scope') === `older:${c1}`);
  h.resolveSnapshot(older1, {
    revision: 0,
    cursor: c1,
    items: [{
      key: c1,
      value: {
        now: new Date(t0).toISOString(),
        from: new Date(t0 - 600_000).toISOString(),
        to: new Date(t0 - 60_000).toISOString(),
        covered_from: new Date(t0 - 600_000).toISOString(),
        started: new Date(t0 - 600_000).toISOString(),
        points: [makePoint('p-b1-old', t0 - 200_000)],
      },
    }],
  });
  await h.flush();
  assert.equal(h.gap, false);
  assert.equal(h.liveError(), '');
  assert.equal(h.store.getSnapshot(h.samplesDesc).status, 'ready');
  assert.equal(h.controller.state().coveredBaseline, 1);

  // A reset now arrives AFTER backfill: WS live_reset + HTTP 410 on ?after=c1.
  await h.advance(3_000);
  socket.reset(head, 'history_expired');
  await h.flush();
  await h.advance(1_000);
  socket.ready(1, EPOCH_B);
  await h.flush();
  const afterReq = h.requests.findLast((r) => r.url.pathname === '/api/live/monitor.samples' && r.url.searchParams.get('after') === c1);
  afterReq.resolve({ ok: false, status: 410, data: { error: 'history_expired' } });
  await h.flush();

  // The prior baseline (coveredBaseline=1, gaps=[]) must NOT be resolved while
  // the replacement baseline is pending: no false "healthy".
  assert.equal(h.store.getSnapshot(h.samplesDesc).error, 'history_expired');
  assert.notEqual(h.liveError(), '');
  // A tick in the pending window must also not flash healthy.
  h.controller.tick();
  assert.equal(h.store.getSnapshot(h.samplesDesc).error, 'history_expired');
  assert.notEqual(h.liveError(), '');

  // Baseline 2 (same Series; recent 60 s intact, eviction older) arrives.
  const tReset = h.now;
  const c2 = makeCursor(EPOCH_B, 5, tReset);
  const baseSamples2 = h.requests.findLast((r) => r.url.pathname === '/api/live/monitor.samples' && !r.url.searchParams.has('after') && !r.url.searchParams.has('scope'));
  h.resolveSnapshot(baseSamples2, {
    epoch: EPOCH_B,
    revision: 1,
    cursor: c2,
    items: [{
      key: c2,
      value: {
        now: new Date(tReset).toISOString(),
        from: new Date(tReset - 60_000).toISOString(),
        to: new Date(tReset).toISOString(),
        covered_from: new Date(tReset - 60_000).toISOString(),
        started: new Date(t0 - 120_000).toISOString(), // continuous: baseStarted < priorEnd
        points: [makePoint('p-b2', tReset - 5_000)],
      },
    }],
  });
  await h.flush();
  // Still not healthy: the replacement baseline's older read has not covered yet.
  assert.equal(h.store.getSnapshot(h.samplesDesc).error, 'history_expired');
  assert.notEqual(h.liveError(), '');

  // older:c2 fails transiently (503) once, then succeeds cleanly. The warning
  // must persist across the whole fetch, including the transient retry.
  const olderC2 = () => h.requests.filter((r) => r.url.searchParams.get('scope') === `older:${c2}`);
  olderC2()[0].resolve({ ok: false, status: 503, data: { error: 'source_unavailable' } });
  await h.flush();
  assert.notEqual(h.liveError(), '');
  await h.advance(1_000); // first retry backoff
  assert.equal(olderC2().length, 2);
  h.resolveSnapshot(olderC2()[1], {
    epoch: EPOCH_B,
    revision: 0,
    cursor: c2,
    items: [{
      key: c2,
      value: {
        now: new Date(tReset).toISOString(),
        from: new Date(tReset - 600_000).toISOString(),
        to: new Date(tReset - 60_000).toISOString(),
        covered_from: new Date(tReset - 600_000).toISOString(),
        started: new Date(t0 - 120_000).toISOString(),
        points: [makePoint('p-b2-old', tReset - 300_000)],
      },
    }],
  });
  await h.flush();

  // Only now — once the replacement baseline actually established coverage —
  // does the warning clear.
  assert.equal(h.store.getSnapshot(h.samplesDesc).status, 'ready');
  assert.equal(h.store.getSnapshot(h.samplesDesc).error, null);
  assert.equal(h.liveError(), '');
  assert.equal(h.gap, false);
  h.controller.destroy();
  h.store.stop();
});

test('a second reset while a prior gap ages out holds the warning until the new baseline recovers', async () => {
  const h = createHarness();
  const socket = h.connectSocket();
  h.store.subscribe(h.samplesDesc, h.sync);
  let head = socket.ready(1, EPOCH_A);
  await h.flush();

  const t0 = h.now;
  const c1 = makeCursor(EPOCH_A, 1, t0);
  h.resolveSnapshot(h.requests[0], {
    revision: 1,
    cursor: c1,
    items: [{
      key: c1,
      value: {
        now: new Date(t0).toISOString(),
        from: new Date(t0 - 60_000).toISOString(),
        to: new Date(t0).toISOString(),
        covered_from: new Date(t0 - 60_000).toISOString(),
        started: new Date(t0 - 600_000).toISOString(),
        points: [makePoint('p-b1', t0 - 10_000)],
      },
    }],
  });
  await h.flush();
  h.resolveSnapshot(h.requests.find((r) => r.url.searchParams.get('scope') === `older:${c1}`), {
    revision: 0,
    cursor: c1,
    items: [{
      key: c1,
      value: {
        now: new Date(t0).toISOString(),
        from: new Date(t0 - 600_000).toISOString(),
        to: new Date(t0 - 60_000).toISOString(),
        covered_from: new Date(t0 - 600_000).toISOString(),
        started: new Date(t0 - 600_000).toISOString(),
        points: [makePoint('p-b1-old', t0 - 200_000)],
      },
    }],
  });
  await h.flush();
  assert.equal(h.gap, false);
  assert.equal(h.liveError(), '');

  // Reset #1 (no durable store) -> Baseline 2 with a CONFIRMED reset gap that
  // keeps historyLost set; the gap will not age out for ~600 s.
  await h.advance(5_000);
  const tReset1 = h.now;
  socket.reset(head, 'history_expired');
  await h.flush();
  await h.advance(1_000);
  head = socket.ready(1, EPOCH_B);
  await h.flush();
  h.requests.findLast((r) => r.url.pathname === '/api/live/monitor.samples' && r.url.searchParams.get('after') === c1)
    .resolve({ ok: false, status: 410, data: { error: 'history_expired' } });
  await h.flush();
  const c2at = tReset1 + 1_000;
  const c2 = makeCursor(EPOCH_B, 5, c2at);
  h.resolveSnapshot(h.requests.findLast((r) => r.url.pathname === '/api/live/monitor.samples' && !r.url.searchParams.has('after') && !r.url.searchParams.has('scope')), {
    epoch: EPOCH_B,
    revision: 1,
    cursor: c2,
    items: [{
      key: c2,
      value: {
        now: new Date(c2at).toISOString(),
        from: new Date(c2at - 60_000).toISOString(),
        to: new Date(c2at).toISOString(),
        covered_from: new Date(tReset1).toISOString(),
        started: new Date(tReset1).toISOString(), // priorEnd (t0) < started -> confirmed reset gap
        points: [makePoint('p-b2', tReset1 - 2_000)],
      },
    }],
  });
  await h.flush();
  h.resolveSnapshot(h.requests.findLast((r) => r.url.searchParams.get('scope') === `older:${c2}`), {
    epoch: EPOCH_B,
    revision: 0,
    cursor: c2,
    items: [{
      key: c2,
      value: {
        now: new Date(c2at).toISOString(),
        from: new Date(c2at - 600_000).toISOString(),
        to: new Date(c2at - 60_000).toISOString(),
        covered_from: new Date(tReset1).toISOString(),
        started: new Date(tReset1).toISOString(),
        points: [],
      },
    }],
  });
  await h.flush();
  assert.equal(h.gap, true);
  assert.equal(h.store.getSnapshot(h.samplesDesc).error, 'history_expired');
  assert.equal(h.controller.state().coveredBaseline, 2);

  const subHead = (epoch) => ({ id: h.sent.findLast((m) => m.type === 'live_subscribe' && m.stream === 'monitor.samples').id, epoch, revision: 1 });
  const age = async (ms, epoch) => {
    for (let elapsed = 0; elapsed < ms; elapsed += 30_000) {
      await h.advance(Math.min(30_000, ms - elapsed));
      socket.heartbeat([subHead(epoch)]);
      for (const req of h.requests) {
        if (!req.resolved) req.resolve({ ok: false, status: 304, session: 'op-1' });
      }
      await h.flush();
    }
  };

  // Advance ~594 s: the reset-1 gap is near aging but NOT yet gone; the warning
  // must persist throughout.
  await age(t0 + 600_000 - h.now, EPOCH_B);
  assert.equal(h.gap, true);
  assert.equal(h.store.getSnapshot(h.samplesDesc).error, 'history_expired');

  // Reset #2 arrives (expiredSignal already true -> no edge, resetPending stays
  // false) and the replacement Baseline 3 snapshot fetch fails transiently.
  socket.reset(head, 'history_expired');
  await h.flush();
  await h.advance(1_000);
  head = socket.ready(1, EPOCH_C);
  await h.flush();
  h.requests.findLast((r) => r.url.pathname === '/api/live/monitor.samples' && r.url.searchParams.get('after') === c2)
    .resolve({ ok: false, status: 410, data: { error: 'history_expired' } });
  await h.flush();
  const base3Req = () => h.requests.findLast((r) => r.url.pathname === '/api/live/monitor.samples' && !r.url.searchParams.has('after') && !r.url.searchParams.has('scope') && !r.resolved);
  const b3first = base3Req();
  assert.ok(b3first, 'baseline 3 fetch issued');
  b3first.resolve({ ok: false, status: 503, data: { error: 'source_unavailable' } });
  await h.flush();

  // The reset-1 gap ages out while Baseline 3 is still failing to load. The
  // superseded baseline must NOT be resolved early (skipAfter still set): no
  // false "healthy".
  await h.advance(12_000);
  socket.heartbeat([subHead(EPOCH_C)]);
  h.controller.tick();
  await h.flush();
  // The gap aged out and the controller tried to resolve baseline 2, but the
  // store must hold it (skipAfter) because baseline 3 has not landed: not healthy.
  assert.equal(h.gap, false, 'reset-1 gap aged out');
  assert.notEqual(h.liveError(), '');
  assert.notEqual(h.store.getSnapshot(h.samplesDesc).status, 'ready');

  // Baseline 3 finally lands (store-backed, unverified) and its older read
  // establishes coverage -> only now does the warning clear.
  const tReset2 = h.now;
  const c3 = makeCursor(EPOCH_C, 2, tReset2);
  let b3 = base3Req();
  for (let i = 0; i < 30 && !b3; i++) { await h.advance(10_000); socket.heartbeat([subHead(EPOCH_C)]); await h.flush(); b3 = base3Req(); }
  assert.ok(b3, 'baseline 3 retry fetch issued');
  h.resolveSnapshot(b3, {
    epoch: EPOCH_C,
    revision: 1,
    cursor: c3,
    items: [{
      key: c3,
      value: {
        now: new Date(tReset2).toISOString(),
        from: new Date(tReset2 - 60_000).toISOString(),
        to: new Date(tReset2).toISOString(),
        covered_from: new Date(tReset2 - 30_000).toISOString(),
        started: new Date(tReset2 - 30_000).toISOString(),
        incomplete: true,
        unverified: true,
        loss: 'before_series_start',
        points: [makePoint('p-b3', tReset2 - 1_000)],
      },
    }],
  });
  await h.flush();
  // Baseline 3 landed but its older read has NOT run yet: because baseline 2 was
  // never resolved early, historyLost is still set, so the store must not be
  // falsely healthy here (this is exactly what regresses without the fix).
  assert.ok(
    !(h.store.getSnapshot(h.samplesDesc).status === 'ready' && h.store.getSnapshot(h.samplesDesc).error === null),
    'no false healthy before baseline 3 older read establishes coverage',
  );
  const older3 = h.requests.findLast((r) => r.url.searchParams.get('scope') === `older:${c3}`);
  assert.ok(older3, 'baseline 3 older read issued');
  h.resolveSnapshot(older3, {
    epoch: EPOCH_C,
    revision: 0,
    cursor: c3,
    items: [{
      key: c3,
      value: {
        now: new Date(tReset2).toISOString(),
        from: new Date(tReset2 - 600_000).toISOString(),
        to: new Date(tReset2 - 60_000).toISOString(),
        covered_from: new Date(tReset2 - 30_000).toISOString(),
        started: new Date(tReset2 - 30_000).toISOString(),
        incomplete: true,
        unverified: true,
        loss: 'before_series_start',
        points: [],
      },
    }],
  });
  await h.flush();
  h.controller.tick();
  assert.equal(h.gap, false);
  assert.equal(h.store.getSnapshot(h.samplesDesc).status, 'ready');
  assert.equal(h.store.getSnapshot(h.samplesDesc).error, null);
  assert.equal(h.liveError(), '');
  h.controller.destroy();
  h.store.stop();
});
