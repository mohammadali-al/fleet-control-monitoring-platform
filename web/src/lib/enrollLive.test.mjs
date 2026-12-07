import assert from 'node:assert/strict';
import test from 'node:test';
import { createLiveStore } from './liveStore.js';
import { describeLiveKey, liveAdapters } from './liveWire.js';
import { ENROLL_SCOPE_HEADER, reconcileLiveTopic, registerEnrollAdapters } from './enrollLive.js';

registerEnrollAdapters();

const flush = () => new Promise((resolve) => setTimeout(resolve, 0));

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
        disconnect: (reset) => store.disconnect(connection, reset),
        ready(subId, revision, epoch = 'ep1', extras = {}) {
          emit({ type: 'live_ready', id: subId, epoch, revision, ...extras });
        },
        patch(subId, base, changes, epoch = 'ep1') {
          emit({ type: 'live_patch', id: subId, epoch, base_revision: base, revision: base + 1, ...changes });
        },
      };
    },
  };
}

function subIdFor(sent, stream) {
  return sent.findLast((m) => m.type === 'live_subscribe' && m.stream === stream)?.id;
}

test('enroll.machines distinguishes disabled vs supported-but-empty and prevents deletion resurrection', async () => {
  const f = fixture();
  const socket = f.link({ 'enroll.machines': 'latest', machines: 'latest' });
  const emDesc = describeLiveKey('enroll.machines', {});
  const release = f.store.subscribe(emDesc, () => {});
  const emId = subIdFor(f.sent, 'enroll.machines');
  socket.ready(emId, 1);
  await flush();

  // Disabled enrollment on supported server.
  f.requests[0].resolve({
    ok: true, status: 200, session: 'operator-1', etag: '"ep1-1"',
    data: { epoch: 'ep1', revision: 1, items: [], meta: { enabled: false } },
  });
  await flush();
  assert.deepEqual(f.store.getSnapshot(emDesc).data, { enabled: false, machines: [] });
  assert.equal(f.store.getSnapshot(emDesc).status, 'ready');

  // Supported-but-empty -> patch meta enabled:true, then upsert, then deletion during safety refresh.
  socket.patch(emId, 1, { meta: { enabled: true } });
  assert.deepEqual(f.store.getSnapshot(emDesc).data, { enabled: true, machines: [] });

  socket.patch(emId, 2, { upserts: [{ key: 'e1', value: { id: 'e1', role: 'worker', online: false, stopped: false } }] });
  assert.equal(f.store.getSnapshot(emDesc).data.machines.length, 1);

  f.store.refresh(emDesc);
  await flush();
  assert.equal(f.requests.length, 2);
  // Delete e1 via push while rev=3 snapshot is in flight.
  socket.patch(emId, 3, { removals: ['e1'] });
  f.requests[1].resolve({
    ok: true, status: 200, session: 'operator-1', etag: '"ep1-3"',
    data: { epoch: 'ep1', revision: 3, items: [{ key: 'e1', value: { id: 'e1', role: 'worker', online: false, stopped: false } }], meta: { enabled: true } },
  });
  await flush();
  assert.deepEqual(f.store.getSnapshot(emDesc).data.machines, []);
  assert.equal(f.store.getSnapshot(emDesc).status, 'ready');
  release();
  f.store.stop();
});

test('enroll.machines falls back to legacy adapter for old or partial servers', async () => {
  const f = fixture();
  const socket = f.link({ machines: 'latest' });
  const emDesc = describeLiveKey('enroll.machines', {});
  const release = f.store.subscribe(emDesc, () => {});
  await flush();
  assert.equal(f.requests[0].url.pathname, '/api/enroll/machines');

  // Legacy 404 means disabled.
  f.requests[0].resolve({ ok: false, status: 404, data: { error: 'not found' } });
  await flush();
  assert.equal(f.store.getSnapshot(emDesc).status, 'unavailable');
  assert.equal(f.store.getSnapshot(emDesc).data, undefined);

  // Legacy 200 enabled + legacy removal event.
  await f.advance(2000);
  assert.equal(f.requests.length, 2);
  f.requests[1].resolve({
    ok: true, status: 200,
    data: { machines: [{ id: 'tok-1', role: 'worker', online: true, stopped: false }] },
  });
  await flush();
  assert.equal(f.store.getSnapshot(emDesc).data.enabled, true);
  assert.equal(f.store.getSnapshot(emDesc).data.legacy, true);
  assert.equal(f.store.getSnapshot(emDesc).data.machines.length, 1);

  socket.emit({ type: 'machine', machine: { id: 'tok-1', enrolled_via: 'token', removed: true } });
  assert.equal(f.store.getSnapshot(emDesc).data.machines.length, 0);
  release();
  f.store.stop();
});

test('enroll.token uses header-only scope, sequences two tokens cleanly, and stays unaffected by unrelated machine bursts', async () => {
  assert.equal(describeLiveKey('enroll.token', {}), null);
  assert.equal(describeLiveKey('enroll.token', { handle: '' }), null);
  assert.equal(describeLiveKey('enroll.token', { handle: 'bad.handle' }), null);

  const f = fixture();
  const socket = f.link({ machines: 'latest', 'enroll.machines': 'latest', 'enroll.token': 'latest' });

  const mDesc = describeLiveKey('machines', {});
  const emDesc = describeLiveKey('enroll.machines', {});
  const t1Desc = describeLiveKey('enroll.token', { handle: 'handle-token-1' });
  const t2Desc = describeLiveKey('enroll.token', { handle: 'handle-token-2' });

  const relM = f.store.subscribe(mDesc, () => {});
  const relEM = f.store.subscribe(emDesc, () => {});
  const relT1 = f.store.subscribe(t1Desc, () => {});

  const mId = subIdFor(f.sent, 'machines');
  const emId = subIdFor(f.sent, 'enroll.machines');
  const t1Id = subIdFor(f.sent, 'enroll.token');

  socket.ready(mId, 1);
  socket.ready(emId, 1);
  socket.ready(t1Id, 1);
  await flush();

  const t1Req = f.requests.find((r) => r.url.pathname === '/api/live/enroll.token');
  assert.ok(t1Req, 'expected snapshot request for enroll.token');
  assert.equal(t1Req.url.search, '', 'handle must NOT be in URL query string');
  assert.equal(t1Req.options.headers?.[ENROLL_SCOPE_HEADER], 'handle-token-1');

  // Switch to token 2 before token 1 finishes bootstrapping; token 1 must unsubscribe and abort.
  relT1();
  const relT2 = f.store.subscribe(t2Desc, () => {});
  assert.ok(f.sent.some((m) => m.type === 'live_unsubscribe' && m.id === t1Id));
  assert.equal(t1Req.options.signal.aborted, true);

  const t2Id = subIdFor(f.sent, 'enroll.token');
  socket.ready(t2Id, 1);
  await flush();

  // Resolve machines + enroll.machines + late token 1 + current token 2.
  const mReq = f.requests.find((r) => r.url.pathname === '/api/live/machines');
  const emReq = f.requests.find((r) => r.url.pathname === '/api/live/enroll.machines');
  const t2Req = f.requests.findLast((r) => r.url.pathname === '/api/live/enroll.token');
  assert.equal(t2Req.options.headers?.[ENROLL_SCOPE_HEADER], 'handle-token-2');
  assert.equal(t2Req.url.search, '');

  mReq.resolve({
    ok: true, status: 200, session: 'operator-1', etag: '"ep1-1"',
    data: { epoch: 'ep1', revision: 1, items: [{ key: 'w1', value: { id: 'w1', state: 'online' } }], meta: { server_version: '1.0' } },
  });
  emReq.resolve({
    ok: true, status: 200, session: 'operator-1', etag: '"ep1-1"',
    data: { epoch: 'ep1', revision: 1, items: [], meta: { enabled: true } },
  });
  t1Req.resolve({
    ok: true, status: 200, session: 'operator-1', etag: '"ep1-1"',
    data: { epoch: 'ep1', revision: 1, items: [{ key: 'status', value: { state: 'used', machine_id: 'old-box' } }] },
  });
  t2Req.resolve({
    ok: true, status: 200, session: 'operator-1', etag: '"ep1-1"',
    data: { epoch: 'ep1', revision: 1, items: [{ key: 'status', value: { state: 'pending' } }] },
  });
  await flush();

  assert.deepEqual(f.store.getSnapshot(t2Desc).data, { state: 'pending', machine_id: '' });

  // Fleet update burst on machines stream must cause zero extra GETs on any stream.
  const reqCountBefore = f.requests.length;
  for (let i = 1; i <= 10; i++) {
    socket.patch(mId, i, {
      upserts: [{ key: 'w1', value: { id: 'w1', state: 'online', agent_update: { status: 'downloading', target_version: '2.0' }, seq: i } }],
    });
  }
  await flush();
  assert.equal(f.requests.length, reqCountBefore);
  assert.equal(f.store.getSnapshot(mDesc).data.machines[0].seq, 10);

  // Token 2 expires/used -> UI releases subscription immediately.
  socket.patch(t2Id, 1, { upserts: [{ key: 'status', value: { state: 'used', machine_id: 'tok-new' } }] });
  assert.deepEqual(f.store.getSnapshot(t2Desc).data, { state: 'used', machine_id: 'tok-new' });
  relT2();
  assert.ok(f.sent.some((m) => m.type === 'live_unsubscribe' && m.id === t2Id));

  relM();
  relEM();
  f.store.stop();
});

test('enroll.token reports unsupported_stream on old servers so sole legacy adapter takes over', async () => {
  const f = fixture();
  f.link({ machines: 'latest', 'enroll.machines': 'latest' });
  const tDesc = describeLiveKey('enroll.token', { handle: 'handle-1' });
  const rel = f.store.subscribe(tDesc, () => {});
  await flush();
  const snap = f.store.getSnapshot(tDesc);
  assert.equal(snap.status, 'unavailable');
  assert.equal(snap.error, 'unsupported_stream');
  assert.equal(f.requests.length, 0);
  assert.equal(liveAdapters['enroll.token'].legacy, undefined);
  rel();
  f.store.stop();
});

test('reconcileLiveTopic skips redundant GET when push already landed and fences stale GETs', async () => {
  const f = fixture();
  const socket = f.link({ 'enroll.machines': 'latest' });
  const emDesc = describeLiveKey('enroll.machines', {});
  const rel = f.store.subscribe(emDesc, () => {});
  const emId = subIdFor(f.sent, 'enroll.machines');
  socket.ready(emId, 1);
  await flush();

  f.requests[0].resolve({
    ok: true, status: 200, session: 'operator-1', etag: '"ep1-1"',
    data: { epoch: 'ep1', revision: 1, items: [{ key: 'e1', value: { id: 'e1', stopped: false } }], meta: { enabled: true } },
  });
  await flush();

  // Push already detached e1 -> reconcileLiveTopic must issue 0 GETs.
  socket.patch(emId, 1, { removals: ['e1'] });
  await reconcileLiveTopic(
    f.store,
    'enroll.machines',
    undefined,
    () => f.store.refresh(emDesc),
    (data) => Boolean(data?.machines && !data.machines.some((m) => m.id === 'e1'))
  );
  assert.equal(f.requests.length, 1);

  // When not yet pushed, reconcileLiveTopic calls refresh once and fences a stale in-flight GET.
  const recPromise = reconcileLiveTopic(
    f.store,
    'enroll.machines',
    undefined,
    () => f.store.refresh(emDesc),
    (data) => Boolean(data?.machines?.some((m) => m.id === 'e2'))
  );
  await flush();
  assert.equal(f.requests.length, 2);
  f.requests[1].resolve({
    ok: true, status: 200, session: 'operator-1', etag: '"ep1-2"',
    data: { epoch: 'ep1', revision: 2, items: [], meta: { enabled: true } },
  });
  await flush();
  assert.equal(f.requests.length, 3);
  f.requests[2].resolve({
    ok: true, status: 200, session: 'operator-1', etag: '"ep1-3"',
    data: { epoch: 'ep1', revision: 3, items: [{ key: 'e2', value: { id: 'e2' } }], meta: { enabled: true } },
  });
  await recPromise;
  assert.equal(f.store.getSnapshot(emDesc).data.machines[0].id, 'e2');

  rel();
  f.store.stop();
});
