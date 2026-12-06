import assert from 'node:assert/strict';
import test from 'node:test';
import { createLiveStore, initialLiveState } from './liveStore.js';
import { describeLiveKey, liveAdapters } from './liveWire.js';

const machine = (id, fields = {}) => ({ key: id, value: { id, ...fields } });
const machines = describeLiveKey('machines', {});
const append = describeLiveKey('results', { scope: 'report' });

function fixture() {
  let time = 0;
  let id = 0;
  let visible = true;
  const timers = new Map();
  const requests = [];
  const sent = [];
  const closed = [];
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
    isVisible: () => visible,
  });
  store.start();

  return {
    store, sent, requests, closed, timers,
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
    visible(value) {
      visible = value;
      store.visibilityChanged();
    },
    link(streams, session = 'operator-1') {
      const connection = ++id;
      store.connect(connection, (message) => { sent.push(message); return true; }, () => closed.push(connection));
      const emit = (frame, bytes) => store.onMessage(connection, frame, bytes);
      if (streams === null) emit({ type: 'hello' });
      else if (streams !== undefined) emit({ type: 'hello', live: { version: 1, streams, session, heartbeat_ms: 5000 } });
      return {
        emit, disconnect: (reset) => store.disconnect(connection, reset),
        ready(revision, epoch = 'a', extras = {}) {
          const subscribe = sent.findLast((message) => message.type === 'live_subscribe');
          const head = { id: subscribe.id, epoch, revision };
          emit({ type: 'live_ready', ...head, ...extras });
          return head;
        },
        patch(head, base, changes) {
          emit({ type: 'live_patch', ...head, base_revision: base, revision: base + 1, ...changes });
        },
      };
    },
  };
}

const flush = () => new Promise((resolve) => setImmediate(resolve));

function snapshot(request, revision, items, other = {}) {
  const { epoch = 'a', session = 'operator-1', ...fields } = other;
  request.resolve({
    ok: true, status: 200, session, etag: `"${epoch}-${revision}"`,
    data: { epoch, revision, items, meta: { server_version: 'v1' }, ...fields },
  });
}

function legacy(request, items, version = 'old') {
  request.resolve({ ok: true, status: 200, data: { machines: items.map((item) => item.value), server_version: version } });
}

const ids = (store, desc = machines) => store.getSnapshot(desc).data?.machines?.map((row) => row.id);
const types = (fixture, type) => fixture.sent.filter((message) => message.type === type);

test('stream names accept token segments separated by single dots within 48 characters', () => {
  const accepted = [
    'machines', 'a.b', 'a.b.c', 'monitor.samples', 'monitor.config', 'monitor.overlays',
    'commands.list', 'commands.output', 'A_1.b-2', 'a'.repeat(48), `a.${'b'.repeat(46)}`,
  ];
  for (const stream of accepted) {
    const desc = describeLiveKey(stream);
    assert.equal(desc?.stream, stream);
    assert.equal(desc.scope, '');
    assert.equal(desc.key, JSON.stringify([stream, '']));
  }
  const rejected = [
    '', '.', '.a', 'a.', 'a..b', 'a...b', 'a'.repeat(49), `a.${'b'.repeat(47)}`,
    'a/b', 'a b', 'a:b', 'a?b', 'a\\b', 'a\u00e9.b', 'a.b\n', 'a.b\r', 'a.b\u2028', 'a.b\u2029',
    null, undefined, 42,
  ];
  for (const stream of rejected) assert.equal(describeLiveKey(stream), null, JSON.stringify(stream));
});

test('namespaced descriptors retain adapter and scope validation', () => {
  const adapter = { normalize: (params) => params?.scope === 'private' ? 'private' : null };
  const adapters = { 'monitor.samples': adapter };
  const desc = describeLiveKey('monitor.samples', { scope: 'private' }, adapters);
  assert.equal(desc.adapter, adapter);
  assert.equal(desc.scope, 'private');
  assert.equal(desc.key, JSON.stringify(['monitor.samples', 'private']));
  assert.equal(describeLiveKey('monitor.samples', { scope: 'a.b' }, adapters), null);
  assert.equal(describeLiveKey('monitor.samples', { unexpected: true }), null);
  assert.equal(describeLiveKey('monitor.samples', { scope: 'a'.repeat(161) }), null);
});

test('namespaced streams subscribe and bootstrap without relaxing epoch or page tokens', async () => {
  for (const invalid of [null, 'epoch', 'page']) {
    const f = fixture();
    const desc = describeLiveKey('monitor.samples');
    const socket = f.link({ 'monitor.samples': 'latest' });
    const release = f.store.subscribe(desc, () => {});
    assert.equal(types(f, 'live_subscribe').at(-1).stream, 'monitor.samples');
    socket.ready(1);
    await flush();
    assert.equal(f.requests[0].url.pathname, '/api/live/monitor.samples');
    const fields = invalid === 'epoch' ? { epoch: 'a.b' }
      : invalid === 'page' ? { page: 'a.b', next: 1 } : {};
    snapshot(f.requests[0], 1, [machine('sample')], fields);
    await flush();
    const state = f.store.getSnapshot(desc);
    if (invalid) {
      assert.notEqual(state.status, 'ready');
      assert.equal(state.data, initialLiveState.data);
      assert.equal(f.requests.length, 1);
    } else {
      assert.equal(state.status, 'ready');
      assert.equal(types(f, 'live_ack').at(-1).revision, 1);
    }
    release();
    f.store.stop();
  }
});

test('late consumers share one subscription, bootstrap, cache and safety timer', async () => {
  const f = fixture();
  const socket = f.link({ machines: 'latest' });
  assert.equal(f.sent.length, 0);
  let notifications = 0;
  const release = f.store.subscribe(machines, () => notifications++);
  const releaseSecond = f.store.subscribe(describeLiveKey('machines'), () => {});
  assert.equal(types(f, 'live_subscribe').length, 1);
  const head = socket.ready(1);
  await flush();
  assert.equal(f.requests.length, 1);
  assert.strictEqual(f.store.refresh(machines), f.store.refresh(machines));
  socket.patch(head, 1, { removals: ['delete'], upserts: [machine('insert')] });
  socket.patch(head, 1, { removals: ['delete'], upserts: [machine('insert')] });
  assert.equal(types(f, 'live_ack').length, 0);
  snapshot(f.requests[0], 1, [machine('delete'), machine('keep')]);
  await flush();
  assert.deepEqual(ids(f.store), ['insert', 'keep']);
  const view = f.store.getSnapshot(machines);
  assert.equal(view.status, 'ready');
  assert.strictEqual(view, f.store.getSnapshot(machines));
  assert.equal(types(f, 'live_ack').at(-1).revision, 2);
  assert.ok(notifications > 0);

  release();
  assert.equal(types(f, 'live_unsubscribe').length, 0);
  for (let i = 0; i < 5; i++) {
    await f.advance(5000);
    socket.emit({ type: 'live_heartbeat', heads: [{ ...head, revision: 2 }] });
  }
  await f.advance(4999);
  assert.equal(f.requests.length, 1);
  await f.advance(1);
  assert.equal(f.requests.length, 2);
  assert.equal(f.requests[1].options.etag, '"a-1"');
  assert.equal(f.timers.size, 1);

  releaseSecond();
  assert.equal(types(f, 'live_unsubscribe').length, 1);
  assert.equal(f.requests[1].options.signal.aborted, true);
  assert.strictEqual(f.store.getSnapshot(machines).data, view.data);
  assert.equal(f.store.getSnapshot(machines).status, 'stale');
  await f.advance(120000);
  assert.strictEqual(f.store.getSnapshot(machines), initialLiveState);
});

test('safety refresh keeps push flowing and ignores a snapshot behind an accepted deletion', async () => {
  const f = fixture();
  const socket = f.link({ machines: 'latest' });
  f.store.subscribe(machines, () => {});
  const head = socket.ready(1);
  await flush();
  snapshot(f.requests[0], 1, [machine('gone')]);
  await flush();

  f.store.refresh(machines);
  await flush();
  socket.patch(head, 1, {
    removals: ['gone'], upserts: [machine('new')], meta: { server_version: 'v2' },
  });
  snapshot(f.requests[1], 1, [machine('gone')]);
  await flush();
  assert.deepEqual(ids(f.store), ['new']);
  assert.equal(f.store.getSnapshot(machines).data.server_version, 'v2');
  assert.equal(f.store.getSnapshot(machines).status, 'ready');
});

test('old servers and missing advertised topics choose one legacy adapter', async () => {
  for (const topics of [null, { results: 'append' }]) {
    const f = fixture();
    const socket = f.link(topics);
    f.store.subscribe(machines, () => {});
    await flush();
    assert.equal(f.requests[0].url.pathname, '/api/machines');
    assert.equal(f.sent.length, 0);
    socket.emit({ type: 'machine_removed', on: 'gone' });
    socket.emit({ type: 'machine', machine: { id: 'keep', role: 'new' } });
    legacy(f.requests[0], [machine('gone'), machine('keep', { role: 'old' })], 'fresh metadata');
    await flush();
    assert.deepEqual(f.store.getSnapshot(machines).data, {
      machines: [{ id: 'keep', role: 'new' }], server_version: 'fresh metadata',
    });
  }
});

test('legacy fetch-owned fields advance if distinct pushes overflow tombstone protection', async () => {
  const f = fixture();
  const socket = f.link(null);
  f.store.subscribe(machines, () => {});
  await flush();
  for (let i = 0; i < 4100; i++) socket.emit({ type: 'machine_removed', on: `id-${i}` });
  legacy(f.requests[0], [machine('id-4099')], 'updated');
  await flush();
  assert.deepEqual(ids(f.store), []);
  assert.equal(f.store.getSnapshot(machines).data.server_version, 'updated');
  assert.equal(f.store.getSnapshot(machines).status, 'stale');
  await f.advance(1000);
  legacy(f.requests[1], [machine('real')], 'updated');
  await flush();
  assert.deepEqual(ids(f.store), ['real']);
  assert.equal(f.store.getSnapshot(machines).status, 'ready');
});

test('unmount and A to B to A fence delayed success, error and 404 results', async () => {
  const adapters = {
    example: {
      normalize: ({ scope }) => scope.trim().toLowerCase(),
      legacy: { ...liveAdapters.machines.legacy, url: (scope) => `/api/example/${scope}` },
      present: liveAdapters.machines.present,
    },
  };
  const a = describeLiveKey('example', { scope: ' A ' }, adapters);
  const b = describeLiveKey('example', { scope: 'b' }, adapters);
  for (const late of ['success', 503, 404]) {
    const f = fixture();
    f.link(null);
    const leaveA = f.store.subscribe(a, () => {});
    await flush();
    leaveA();
    const leaveB = f.store.subscribe(b, () => {});
    await flush();
    leaveB();
    f.store.subscribe(describeLiveKey('example', { scope: 'a' }, adapters), () => {});
    await flush();
    assert.deepEqual(f.requests.map(({ url }) => url.pathname), ['/api/example/a', '/api/example/b', '/api/example/a']);
    assert.ok(f.requests[0].options.signal.aborted);
    assert.ok(f.requests[1].options.signal.aborted);
    legacy(f.requests[2], [machine('current')]);
    await flush();
    const accepted = f.store.getSnapshot(a);
    if (late === 'success') legacy(f.requests[0], [machine('obsolete')]);
    else f.requests[0].resolve({ ok: false, status: late, data: { error: 'obsolete request' } });
    legacy(f.requests[1], [machine('obsolete B')]);
    await flush();
    assert.strictEqual(f.store.getSnapshot(a), accepted);
    assert.deepEqual(ids(f.store, a), ['current']);
    assert.equal(f.store.getSnapshot(b).data, undefined);
  }
});

test('a provisional HTTP result is fenced by first ready and authoritative empty is distinct', async () => {
  const f = fixture();
  const socket = f.link({ machines: 'latest' });
  f.store.subscribe(machines, () => {});
  await f.advance(4000);
  assert.equal(f.requests.length, 1);
  assert.equal(f.requests[0].url.pathname, '/api/live/machines');
  snapshot(f.requests[0], 1, [machine('initial')]);
  await flush();
  assert.equal(f.store.getSnapshot(machines).status, 'stale');
  assert.deepEqual(ids(f.store), ['initial']);
  socket.ready(2);
  await flush();
  snapshot(f.requests[1], 2, []);
  await flush();
  assert.equal(f.store.getSnapshot(machines).status, 'ready');
  assert.deepEqual(ids(f.store), []);
});

test('a delayed provisional 404 cannot replace a live snapshot', async () => {
  const f = fixture();
  const socket = f.link({ machines: 'latest' });
  f.store.subscribe(machines, () => {});
  await f.advance(4000);
  socket.ready(2);
  await flush();
  assert.ok(f.requests[0].options.signal.aborted);
  snapshot(f.requests[1], 2, [machine('new')]);
  await flush();
  const view = f.store.getSnapshot(machines);
  f.requests[0].resolve({ ok: false, status: 404, data: { error: 'late' } });
  await flush();
  assert.strictEqual(f.store.getSnapshot(machines), view);
});

test('ordered heads detect a missing final patch and resume with contiguous replay', async () => {
  const f = fixture();
  const socket = f.link({ machines: 'latest' });
  f.store.subscribe(machines, () => {});
  const head = socket.ready(1);
  await flush();
  snapshot(f.requests[0], 1, [machine('existing')]);
  await flush();
  socket.emit({ type: 'live_heartbeat', heads: [{ ...head, revision: 2 }] });
  assert.equal(f.store.getSnapshot(machines).status, 'stale');
  assert.deepEqual(ids(f.store), ['existing']);
  assert.equal(types(f, 'live_ack').at(-1).revision, 1);
  await f.advance(1000);
  const replay = types(f, 'live_subscribe').at(-1);
  assert.equal(replay.revision, 1);
  const next = socket.ready(2, 'a', { replay_from: 1 });
  socket.patch(next, 1, { removals: ['existing'], upserts: [machine('repaired')] });
  assert.deepEqual(ids(f.store), ['repaired']);
  assert.equal(f.store.getSnapshot(machines).status, 'ready');
  assert.equal(f.requests.length, 1);
});

test('quiet stalled socket becomes stale, and reconnect with a new epoch replaces the old revision', async () => {
  const f = fixture();
  const socket = f.link({ machines: 'latest' });
  f.store.subscribe(machines, () => {});
  socket.ready(90);
  await flush();
  snapshot(f.requests[0], 90, [machine('old')]);
  await flush();
  await f.advance(15000);
  assert.equal(f.closed.length, 1);
  assert.equal(f.store.getSnapshot(machines).status, 'stale');
  assert.deepEqual(ids(f.store), ['old']);

  const reconnected = f.link({ machines: 'latest' });
  assert.equal(types(f, 'live_subscribe').at(-1).revision, 90);
  reconnected.ready(1, 'b');
  await flush();
  snapshot(f.requests[1], 1, [machine('current')], { epoch: 'b' });
  await flush();
  assert.equal(f.store.getSnapshot(machines).status, 'ready');
  assert.deepEqual(ids(f.store), ['current']);
});

test('bounded bootstrap buffer overflows explicitly and never acknowledges the missing interval', async () => {
  const f = fixture();
  const socket = f.link({ machines: 'latest' });
  f.store.subscribe(machines, () => {});
  const head = socket.ready(1);
  await flush();
  for (let i = 1; i < 1000; i++) socket.patch(head, i, { upserts: [machine('one', { i })] });
  assert.ok(f.requests[0].options.signal.aborted);
  assert.equal(types(f, 'live_ack').length, 0);
  assert.equal(f.store.getSnapshot(machines).error, 'bootstrap_overflow');
  await f.advance(1000);
  socket.ready(1000);
  await flush();
  snapshot(f.requests[1], 1000, [machine('one', { i: 999 })]);
  snapshot(f.requests[0], 1, [machine('obsolete')]);
  await flush();
  assert.deepEqual(ids(f.store), ['one']);
  assert.equal(f.store.getSnapshot(machines).data.machines[0].i, 999);
  assert.equal(f.requests.length, 2);
});

test('visibility gates the conditional safety check and one return can reconcile stale keys', async () => {
  const f = fixture();
  const socket = f.link(null);
  f.store.subscribe(machines, () => {});
  await flush();
  legacy(f.requests[0], [machine('kept')]);
  await flush();
  f.visible(false);
  await f.advance(60000);
  assert.equal(f.requests.length, 1);
  f.visible(true);
  await f.advance(0);
  assert.equal(f.requests.length, 2);
  f.requests[1].resolve({ ok: false, status: 503, data: { error: 'temporarily unavailable' } });
  await flush();
  assert.equal(f.store.getSnapshot(machines).status, 'stale');
  assert.deepEqual(ids(f.store), ['kept']);
  f.visible(false);
  f.visible(true);
  f.visible(true);
  await flush();
  assert.equal(f.requests.length, 3);
  assert.equal(f.requests[2].url.pathname, '/api/machines');
  socket.disconnect();
});

test('paged snapshots are installed as a unit and expired cuts are retried', async () => {
  const f = fixture();
  const socket = f.link({ machines: 'latest' });
  f.store.subscribe(machines, () => {});
  const head = socket.ready(1);
  await flush();
  snapshot(f.requests[0], 1, [machine('gone')], { page: 'cut', next: 1 });
  await flush();
  assert.equal(f.requests[1].url.searchParams.get('page'), 'cut');
  assert.equal(f.requests[1].url.searchParams.get('offset'), '1');
  assert.equal(f.store.getSnapshot(machines).data, undefined);
  socket.patch(head, 1, { removals: ['gone'] });
  f.requests[1].resolve({ ok: false, status: 409, data: { error: 'snapshot_expired' } });
  await flush();
  await f.advance(1000);
  assert.equal(f.requests[2].url.searchParams.has('page'), false);
  snapshot(f.requests[2], 2, [machine('keep')], { page: 'another-cut', next: 1 });
  await flush();
  snapshot(f.requests[3], 2, [machine('other')]);
  await flush();
  assert.deepEqual(ids(f.store), ['keep', 'other']);
  assert.equal(f.store.getSnapshot(machines).status, 'ready');
});

test('append recovery asks for the missing cursor range and reports a permanently expired history', async () => {
  const f = fixture();
  const socket = f.link({ results: 'append' });
  f.store.subscribe(append, () => {});
  const head = socket.ready(1);
  await flush();
  const record = (key) => ({ key, value: { key } });
  snapshot(f.requests[0], 1, [record('1')], { cursor: '1' });
  await flush();
  socket.emit({ type: 'live_heartbeat', heads: [{ ...head, revision: 3 }] });
  await f.advance(1000);
  const resumed = socket.ready(3);
  await flush();
  assert.equal(f.requests[1].url.searchParams.get('after'), '1');
  snapshot(f.requests[1], 3, [record('2'), record('3')], { after: '1', cursor: '3' });
  await flush();
  assert.deepEqual(f.store.getSnapshot(append).data.items.map((item) => item.key), ['1', '2', '3']);

  socket.emit({ type: 'live_reset', id: resumed.id, reason: 'history_expired' });
  await f.advance(1000);
  socket.ready(1, 'b');
  await flush();
  assert.equal(f.requests[2].url.searchParams.get('after'), '3');
  f.requests[2].resolve({ ok: false, status: 410, data: { error: 'history_expired' } });
  await flush();
  assert.equal(f.requests[3].url.searchParams.has('after'), false);
  snapshot(f.requests[3], 1, [record('10')], { epoch: 'b', cursor: '10' });
  await flush();
  assert.equal(f.store.getSnapshot(append).status, 'stale');
  assert.equal(f.store.getSnapshot(append).error, 'history_expired');
  assert.deepEqual(f.store.getSnapshot(append).data.items.map((item) => item.key), ['10']);
  f.store.refresh(append);
  await flush();
  assert.equal(f.requests[4].url.searchParams.get('after'), '10');
});

test('a new operator session clears cached data and fences the old socket', async () => {
  const f = fixture();
  const first = f.link({ machines: 'latest' });
  f.store.subscribe(machines, () => {});
  const old = first.ready(1);
  await flush();
  snapshot(f.requests[0], 1, [machine('previous')]);
  await flush();
  const second = f.link({ machines: 'latest' }, 'operator-2');
  assert.equal(f.store.getSnapshot(machines).data, undefined);
  assert.equal(types(f, 'live_subscribe').at(-1).revision, undefined);
  first.patch(old, 1, { upserts: [machine('private')] });
  second.ready(1);
  await flush();
  snapshot(f.requests[1], 1, [machine('current')], { session: 'operator-2' });
  await flush();
  assert.deepEqual(ids(f.store), ['current']);
});

test('continuous legacy pushes keep the armed safety deadline and a shared in-flight refresh', async () => {
  const f = fixture();
  const socket = f.link(null);
  f.store.subscribe(machines, () => {});
  await flush();
  legacy(f.requests[0], [machine('one')]);
  await flush();
  const [timer] = f.timers.keys();
  for (let i = 0; i < 1000; i++) {
    socket.emit({ type: 'machine', machine: { id: 'one', i } });
  }
  assert.deepEqual([...f.timers.keys()], [timer]);
  await f.advance(30000);
  assert.equal(f.requests.length, 2);
  assert.strictEqual(f.store.refresh(machines), f.store.refresh(machines));
  socket.emit({ type: 'machine', machine: { id: 'one', i: 1000 } });
  legacy(f.requests[1], [machine('one', { i: 0 })], 'new server version');
  await flush();
  assert.equal(f.store.getSnapshot(machines).data.server_version, 'new server version');
  assert.equal(f.store.getSnapshot(machines).data.machines[0].i, 1000);
});
