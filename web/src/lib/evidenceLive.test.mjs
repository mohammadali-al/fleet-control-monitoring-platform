import assert from 'node:assert/strict';
import test from 'node:test';
import { createLiveStore } from './liveStore.js';
import { describeLiveKey } from './liveWire.js';
import {
  isEvidenceNoBackendError,
  normalizeEvidenceManifestParams,
  normalizeEvidenceSessionsParams,
  reconcileEvidenceTopic,
  registerEvidenceAdapters,
  syncSignature,
} from './evidenceLive.js';

registerEvidenceAdapters();

const flush = () => new Promise((resolve) => setImmediate(resolve));

function fixture() {
  let time = 0;
  let id = 0;
  const timers = new Map();
  const requests = [];
  const sent = [];
  const store = createLiveStore({
    request(url, options) {
      return new Promise((resolve) => requests.push({ url: new URL(url, 'http://fixture'), options, resolve }));
    },
    now: () => time,
    random: () => 0.5,
    setTimer(fn, delay) {
      timers.set(++id, { fn, due: time + delay });
      return id;
    },
    clearTimer: (key) => timers.delete(key),
    isVisible: () => true,
  });
  store.start();

  return {
    store,
    requests,
    sent,
    async advance(ms) {
      const end = time + ms;
      for (let count = 0; ; count++) {
        const [key, timer] = [...timers.entries()].sort((a, b) => a[1].due - b[1].due)[0] ?? [];
        if (!timer || timer.due > end) break;
        assert.ok(count < 500, 'scheduler must make progress');
        time = timer.due;
        timers.delete(key);
        timer.fn();
        await flush();
      }
      time = end;
    },
    link(streams, session = 'operator-1') {
      const connection = ++id;
      store.connect(connection, (message) => { sent.push(message); return true; }, () => {});
      const emit = (frame, bytes) => store.onMessage(connection, frame, bytes);
      if (streams === null) emit({ type: 'hello' });
      else if (streams !== undefined) emit({ type: 'hello', live: { version: 1, streams, session, heartbeat_ms: 5000 } });
      return {
        emit,
        readyFor(stream, scope, revision, epoch = 'e1') {
          const sub = sent.findLast((m) => m.type === 'live_subscribe' && m.stream === stream && m.scope === scope);
          assert.ok(sub, `missing live_subscribe for ${stream} (${scope})`);
          const head = { id: sub.id, epoch, revision };
          emit({ type: 'live_ready', ...head });
          return head;
        },
        patch(head, base, changes) {
          emit({ type: 'live_patch', ...head, base_revision: base, revision: base + 1, ...changes });
        },
      };
    },
  };
}

test('normalized filters and manifest scopes produce canonical cache keys', () => {
  assert.equal(normalizeEvidenceSessionsParams({ q: '  Alpha ', machine: '', kind: '' }), 'q=alpha');
  assert.equal(normalizeEvidenceSessionsParams({ q: 'alpha' }), 'q=alpha');
  assert.equal(
    describeLiveKey('evidence.sessions', { q: '  Alpha ', machine: 'w1', kind: 'oneshot' }).key,
    describeLiveKey('evidence.sessions', { q: 'alpha', machine: 'w1', kind: 'oneshot' }).key
  );
  assert.equal(normalizeEvidenceManifestParams({ machine: ' w1 ' }), 'w1');
  assert.equal(normalizeEvidenceManifestParams({ machine: '../bad' }), null);
  assert.equal(normalizeEvidenceManifestParams({ machine: '' }), null);
  assert.equal(isEvidenceNoBackendError('source_unavailable'), true);
  assert.equal(isEvidenceNoBackendError('the evidence archive is not configured on this server'), true);
  assert.equal(isEvidenceNoBackendError('unknown machine in the archive'), false);
});

test('evidence topics negotiate live vs legacy adapters independently', async () => {
  const f = fixture();
  // Advertise evidence.sync and evidence.sessions, omit evidence.manifest.
  const sock = f.link({ 'evidence.sync': 'latest', 'evidence.sessions': 'latest' });

  const syncDesc = describeLiveKey('evidence.sync');
  const sessDesc = describeLiveKey('evidence.sessions', { q: '', machine: '', kind: '' });
  const manDesc = describeLiveKey('evidence.manifest', { machine: 'w1' });

  const u1 = f.store.subscribe(syncDesc, () => {});
  const u2 = f.store.subscribe(sessDesc, () => {});
  const u3 = f.store.subscribe(manDesc, () => {});
  await flush();

  // Only unsupported evidence.manifest hits its legacy endpoint immediately.
  assert.deepEqual(f.requests.map((r) => r.url.pathname), ['/api/evidence/manifest/w1']);
  f.requests[0].resolve({
    ok: true,
    status: 200,
    data: {
      machine: 'w1',
      segments: [
        { file: 'seg-2.ndjson', start: '2026-12-07T00:02:00Z', end: '2026-12-07T00:03:00Z', bytes: 20, records: 2, records_known: true },
        { file: 'seg-1.ndjson', start: '2026-12-07T00:01:00Z', end: '2026-12-07T00:02:00Z', bytes: 10, records: 1, records_known: false },
      ],
    },
  });
  await flush();
  const manData = f.store.getSnapshot(manDesc).data;
  assert.equal(manData.legacy, true);
  assert.deepEqual(manData.segments.map((s) => s.file), ['seg-1.ndjson', 'seg-2.ndjson']);
  assert.equal(manData.segments[0].records_known, false);

  sock.readyFor('evidence.sync', '', 1);
  sock.readyFor('evidence.sessions', '', 1);
  await flush();
  assert.deepEqual(
    f.requests.slice(1).map((r) => r.url.pathname),
    ['/api/live/evidence.sync', '/api/live/evidence.sessions']
  );

  f.requests[1].resolve({
    ok: true,
    status: 200,
    session: 'operator-1',
    etag: '"e1-1"',
    data: {
      epoch: 'e1',
      revision: 1,
      meta: { disk: { state: 'ok', used_percent: 32, warn_at: 80, pause_at: 90 } },
      items: [{ key: 'w1', value: { machine: 'w1', state: 'online', archived_segments: 1, archived_bytes: 100, sync: { state: 'idle' } } }],
    },
  });
  f.requests[2].resolve({
    ok: true,
    status: 200,
    session: 'operator-1',
    etag: '"e1-1"',
    data: {
      epoch: 'e1',
      revision: 1,
      items: [
        {
          key: 'w1/s-old',
          value: { session: 's-old', machine: 'w1', kind: '', started: '2026-12-07T00:00:00.100000Z', packets: 0, packets_known: false, dropped: 0, dropped_known: false },
        },
        {
          key: 'w1/s-new',
          value: { session: 's-new', machine: 'w1', kind: 'oneshot', command: 'ls', started: '2026-12-07T00:00:00.200000Z', packets: 5, packets_known: true, dropped: 0, dropped_known: true },
        },
      ],
    },
  });
  await flush();

  const sessData = f.store.getSnapshot(sessDesc).data;
  assert.equal(Boolean(sessData.legacy), false);
  assert.deepEqual(sessData.sessions.map((s) => s.session), ['s-new', 's-old']);
  assert.equal(sessData.sessions[1].packets_known, false);

  u1();
  u2();
  u3();
});

test('filter and manifest A -> B -> A switches fence late responses and late errors', async () => {
  const f = fixture();
  const sock = f.link({ 'evidence.sessions': 'latest', 'evidence.manifest': 'latest' });

  const sessA = describeLiveKey('evidence.sessions', { q: 'alpha', machine: '', kind: '' });
  const sessB = describeLiveKey('evidence.sessions', { q: 'beta', machine: '', kind: '' });

  // Visit A, switch to B, then back to A before A1 or B finishes.
  const unA1 = f.store.subscribe(sessA, () => {});
  await flush();
  const headA1 = sock.readyFor('evidence.sessions', 'q=alpha', 1, 'ea');
  await flush();
  const reqA1 = f.requests[0];

  unA1();
  const unB = f.store.subscribe(sessB, () => {});
  await flush();
  sock.readyFor('evidence.sessions', 'q=beta', 1, 'eb');
  await flush();
  const reqB = f.requests[1];

  unB();
  const unA2 = f.store.subscribe(sessA, () => {});
  await flush();
  sock.readyFor('evidence.sessions', 'q=alpha', 2, 'ea');
  await flush();
  const reqA2 = f.requests[2];

  // Resolve current A2 first.
  reqA2.resolve({
    ok: true,
    status: 200,
    session: 'operator-1',
    etag: '"ea-2"',
    data: {
      epoch: 'ea',
      revision: 2,
      items: [{ key: 'w1/s-alpha', value: { session: 's-alpha', machine: 'w1', started: '2026-12-07T00:00:00Z' } }],
    },
  });
  await flush();
  assert.equal(f.store.getSnapshot(sessA).status, 'ready');
  assert.deepEqual(f.store.getSnapshot(sessA).data.sessions.map((s) => s.session), ['s-alpha']);

  // Late B error and late stale A1 response must NOT overwrite current A2 view!
  reqB.resolve({ ok: false, status: 500, data: { error: 'late B failure' } });
  reqA1.resolve({
    ok: true,
    status: 200,
    session: 'operator-1',
    etag: '"ea-1"',
    data: {
      epoch: 'ea',
      revision: 1,
      items: [{ key: 'w1/s-stale', value: { session: 's-stale', machine: 'w1', started: '2026-12-07T00:00:00Z' } }],
    },
  });
  await flush();
  assert.equal(f.store.getSnapshot(sessA).status, 'ready');
  assert.deepEqual(f.store.getSnapshot(sessA).data.sessions.map((s) => s.session), ['s-alpha']);

  // Also test manifest A -> B -> A late 404 fencing.
  const manA = describeLiveKey('evidence.manifest', { machine: 'w1' });
  const manB = describeLiveKey('evidence.manifest', { machine: 'w2' });
  const unMA1 = f.store.subscribe(manA, () => {});
  await flush();
  sock.readyFor('evidence.manifest', 'w1', 1, 'm1');
  await flush();
  const reqMA1 = f.requests[3];

  unMA1();
  const unMB = f.store.subscribe(manB, () => {});
  await flush();
  sock.readyFor('evidence.manifest', 'w2', 1, 'm2');
  await flush();
  const reqMB = f.requests[4];

  unMB();
  const unMA2 = f.store.subscribe(manA, () => {});
  await flush();
  sock.readyFor('evidence.manifest', 'w1', 1, 'm1');
  await flush();
  const reqMA2 = f.requests[5];

  reqMA2.resolve({
    ok: true,
    status: 200,
    session: 'operator-1',
    etag: '"m1-1"',
    data: {
      epoch: 'm1',
      revision: 1,
      items: [{ key: 'seg-w1.ndjson', value: { file: 'seg-w1.ndjson', start: '2026-12-07T00:00:00Z' } }],
    },
  });
  reqMB.resolve({ ok: false, status: 404, data: { error: 'unknown machine in the archive' } });
  reqMA1.resolve({ ok: false, status: 503, data: { error: 'late error' } });
  await flush();
  assert.equal(f.store.getSnapshot(manA).status, 'ready');
  assert.deepEqual(f.store.getSnapshot(manA).data.segments.map((s) => s.file), ['seg-w1.ndjson']);

  unA2();
  unMA2();
  void headA1;
});

test('large paged evidence snapshot assembles all items atomically with no omissions', async () => {
  const f = fixture();
  const sock = f.link({ 'evidence.sessions': 'latest' });
  const sessDesc = describeLiveKey('evidence.sessions');
  const unsub = f.store.subscribe(sessDesc, () => {});
  await flush();

  sock.readyFor('evidence.sessions', '', 1, 'big');
  await flush();

  const page1Items = Array.from({ length: 128 }, (_, i) => ({
    key: `w1/s-${String(i).padStart(3, '0')}`,
    value: { session: `s-${String(i).padStart(3, '0')}`, machine: 'w1', started: `2026-12-07T00:${String(Math.floor(i / 60)).padStart(2, '0')}:${String(i % 60).padStart(2, '0')}Z` },
  }));
  const page2Items = Array.from({ length: 32 }, (_, i) => {
    const idx = 128 + i;
    return {
      key: `w1/s-${String(idx).padStart(3, '0')}`,
      value: { session: `s-${String(idx).padStart(3, '0')}`, machine: 'w1', started: `2026-12-07T00:${String(Math.floor(idx / 60)).padStart(2, '0')}:${String(idx % 60).padStart(2, '0')}Z` },
    };
  });

  f.requests[0].resolve({
    ok: true,
    status: 200,
    session: 'operator-1',
    etag: '"big-1"',
    data: { epoch: 'big', revision: 1, page: 'tok1', next: 128, items: page1Items },
  });
  await flush();
  assert.equal(f.requests[1].url.searchParams.get('page'), 'tok1');
  assert.equal(f.requests[1].url.searchParams.get('offset'), '128');

  f.requests[1].resolve({
    ok: true,
    status: 200,
    session: 'operator-1',
    etag: '"big-1"',
    data: { epoch: 'big', revision: 1, items: page2Items },
  });
  await flush();

  const view = f.store.getSnapshot(sessDesc);
  assert.equal(view.status, 'ready');
  assert.equal(view.data.sessions.length, 160);
  unsub();
});

test('reconcileEvidenceTopic skips GET when live push already landed and retries stale in-flight GET', async () => {
  const f = fixture();
  const sock = f.link({ 'evidence.sync': 'latest' });
  const syncDesc = describeLiveKey('evidence.sync');
  const unsub = f.store.subscribe(syncDesc, () => {});
  await flush();

  const head = sock.readyFor('evidence.sync', '', 1, 'es');
  await flush();
  f.requests[0].resolve({
    ok: true,
    status: 200,
    session: 'operator-1',
    etag: '"es-1"',
    data: {
      epoch: 'es',
      revision: 1,
      meta: { disk: { state: 'ok', used_percent: 25, warn_at: 80, pause_at: 90 } },
      items: [{ key: 'w1', value: { machine: 'w1', state: 'online', sync: { state: 'idle' } } }],
    },
  });
  await flush();

  // 1) Sync-tab activation when ready on supported live stream: zero GETs!
  let refreshes = 0;
  await reconcileEvidenceTopic(f.store, 'evidence.sync', undefined, async () => {
    refreshes++;
    return f.store.refresh(syncDesc);
  });
  assert.equal(refreshes, 0);

  // 2) Post-pull when push already delivered pulling transition: zero GETs!
  const prevSig = syncSignature(f.store.getSnapshot(syncDesc).data.workers[0].sync);
  sock.patch(head, 1, {
    upserts: [{ key: 'w1', value: { machine: 'w1', state: 'online', sync: { state: 'pulling', trigger: 'pull' } } }],
  });
  await flush();
  await reconcileEvidenceTopic(
    f.store,
    'evidence.sync',
    undefined,
    async () => {
      refreshes++;
      return f.store.refresh(syncDesc);
    },
    (data, view) =>
      view?.status === 'ready' &&
      data?.workers?.some((w) => w.machine === 'w1' && (w.sync?.state === 'pulling' || syncSignature(w.sync) !== prevSig))
  );
  assert.equal(refreshes, 0);

  // 3) If push hasn't arrived yet and first GET was stale, reconcile retries once!
  let call = 0;
  await reconcileEvidenceTopic(
    f.store,
    'evidence.sync',
    undefined,
    async () => {
      call++;
      refreshes++;
      if (call === 2) {
        sock.patch(head, 2, {
          upserts: [{ key: 'w1', value: { machine: 'w1', state: 'online', sync: { state: 'done', trigger: 'pull', fetched: 1 } } }],
        });
        await flush();
      }
    },
    (data) => data?.workers?.some((w) => w.machine === 'w1' && w.sync?.state === 'done')
  );
  assert.equal(refreshes, 2);

  unsub();
});
