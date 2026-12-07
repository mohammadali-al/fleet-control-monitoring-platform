import assert from 'node:assert/strict';
import test from 'node:test';
import { createLiveStore } from './liveStore.js';
import { describeLiveKey } from './liveWire.js';
import {
  compareWatchdogEventsDesc,
  formatWatchdogEditorYaml,
  isMachineNotFoundError,
  isNoBackendError,
} from './watchdogLive.js';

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
        ready(revision, epoch = 'a', extras = {}) {
          const sub = sent.findLast((m) => m.type === 'live_subscribe');
          const head = { id: sub.id, epoch, revision };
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

test('watchdog topics choose legacy adapters independently on old or partial servers', async () => {
  const f = fixture();
  // Server advertises watchdog.hosts & watchdog.policy, omits watchdog.events & watchdog.machine.
  const socket = f.link({ 'watchdog.hosts': 'latest', 'watchdog.policy': 'latest' });

  const hostsDesc = describeLiveKey('watchdog.hosts');
  const eventsDesc = describeLiveKey('watchdog.events');
  const policyDesc = describeLiveKey('watchdog.policy');
  const machineDesc = describeLiveKey('watchdog.machine', { scope: 'w1' });

  const r1 = f.store.subscribe(hostsDesc, () => {});
  const r2 = f.store.subscribe(eventsDesc, () => {});
  const r3 = f.store.subscribe(policyDesc, () => {});
  const r4 = f.store.subscribe(machineDesc, () => {});
  await flush();

  // Unsupported topics immediately requested legacy HTTP endpoints; supported ones waited for live_ready.
  assert.deepEqual(
    f.requests.map((r) => r.url.pathname),
    ['/api/watchdog/events', '/api/machines/w1']
  );

  f.requests[0].resolve({
    ok: true,
    status: 200,
    data: { events: [{ machine: 'w1', time: '2026-12-07T00:00:00Z', kind: 'breach' }] },
  });
  f.requests[1].resolve({
    ok: true,
    status: 200,
    data: {
      machine: { id: 'w1', role: 'worker', state: 'online' },
      watchdog: { machine: 'w1', stage: 'none', condition: 'normal' },
      server_version: '0.9.1',
    },
  });
  await flush();

  assert.equal(f.store.getSnapshot(eventsDesc).data.legacy, true);
  assert.equal(f.store.getSnapshot(machineDesc).data.legacy, true);
  assert.equal(f.store.getSnapshot(machineDesc).data.server_version, '0.9.1');

  // Supported hosts & policy subscribe over WS and fetch /api/live/...
  const liveSubs = f.sent.filter((m) => m.type === 'live_subscribe');
  assert.deepEqual(liveSubs.map((m) => m.stream), ['watchdog.hosts', 'watchdog.policy']);
  for (const sub of liveSubs) {
    socket.emit({ type: 'live_ready', id: sub.id, epoch: 'e1', revision: 1 });
  }
  await flush();
  assert.deepEqual(
    f.requests.slice(2).map((r) => r.url.pathname),
    ['/api/live/watchdog.hosts', '/api/live/watchdog.policy']
  );
  f.requests[2].resolve({
    ok: true,
    status: 200,
    session: 'operator-1',
    etag: '"e1-1"',
    data: {
      epoch: 'e1',
      revision: 1,
      items: [{ key: 'w1', value: { machine: 'w1', role: 'worker', condition: 'normal' } }],
      meta: { summary: { normal: 1, acting: 0, alert_only: 0, not_reporting: 0 }, policy: { stored: true } },
    },
  });
  f.requests[3].resolve({
    ok: true,
    status: 200,
    session: 'operator-1',
    etag: '"e1-1"',
    data: {
      epoch: 'e1',
      revision: 1,
      items: [{ key: 'policy', value: { has_profile: true, version: 2, yaml: 'version: 2\n', groups: ['edge'] } }],
    },
  });
  await flush();
  assert.equal(f.store.getSnapshot(hostsDesc).data.legacy, false);
  assert.equal(f.store.getSnapshot(policyDesc).data.legacy, false);
  assert.deepEqual(f.store.getSnapshot(policyDesc).data.groups, ['edge']);

  r1(); r2(); r3(); r4();
  f.store.stop();
});

test('watchdog.events sorts late events, keeps sub-ms order, bounds 100 rows, and reports expired history', async () => {
  const f = fixture();
  const socket = f.link({ 'watchdog.events': 'append' });
  const desc = describeLiveKey('watchdog.events');
  const release = f.store.subscribe(desc, () => {});
  const head = socket.ready(1);
  await flush();

  const items = [];
  for (let i = 1; i <= 102; i++) {
    const sec = String(i % 60).padStart(2, '0');
    const min = String(Math.floor(i / 60)).padStart(2, '0');
    items.push({
      key: `ep-${i}`,
      value: { id: `ep-${i}`, machine: 'w1', time: `2026-12-07T10:${min}:${sec}Z`, kind: 'breach' },
    });
  }
  f.requests[0].resolve({
    ok: true,
    status: 200,
    session: 'operator-1',
    etag: '"a-1"',
    data: { epoch: 'a', revision: 1, items, cursor: 'ep-102' },
  });
  await flush();
  assert.equal(f.store.getSnapshot(desc).data.events.length, 100);
  assert.equal(f.store.getSnapshot(desc).data.events[0]._liveKey, 'ep-102');

  // Late event from w2 (earlier time than ep-102, newer than ep-3) lands in chronological slot.
  socket.patch(head, 1, {
    append: [
      {
        key: 'ep-103',
        value: { id: 'ep-103', machine: 'w2', time: '2026-12-07T10:01:41.500Z', kind: 'action', step: 'throttle' },
      },
    ],
    cursor: 'ep-103',
  });
  const afterLate = f.store.getSnapshot(desc).data.events;
  assert.equal(afterLate.length, 100);
  assert.equal(afterLate[0]._liveKey, 'ep-102');
  assert.equal(afterLate[1]._liveKey, 'ep-103');

  // Sub-millisecond ordering check.
  assert.ok(
    compareWatchdogEventsDesc(
      { time: '2026-12-07T10:00:00.000200Z' },
      { time: '2026-12-07T10:00:00.000100Z' }
    ) < 0
  );

  // History expiry marks stale/history_expired while keeping baseline rows.
  socket.emit({ type: 'live_reset', id: head.id, reason: 'history_expired' });
  await f.advance(1000);
  socket.ready(1, 'b');
  await flush();
  f.requests[1].resolve({ ok: false, status: 410, data: { error: 'history_expired' } });
  await flush();
  f.requests[2].resolve({
    ok: true,
    status: 200,
    session: 'operator-1',
    etag: '"b-1"',
    data: {
      epoch: 'b',
      revision: 1,
      items: [{ key: 'ep-200', value: { id: 'ep-200', machine: 'w1', time: '2026-12-07T10:05:00Z', kind: 'recovered' } }],
      cursor: 'ep-200',
    },
  });
  await flush();
  const expiredView = f.store.getSnapshot(desc);
  assert.equal(expiredView.status, 'stale');
  assert.equal(expiredView.error, 'history_expired');
  assert.equal(expiredView.data.events[0]._liveKey, 'ep-200');

  release();
  f.store.stop();
});

test('watchdog.machine handles A->B->A, burst telemetry alongside watchdog updates, and deletion', async () => {
  const f = fixture();
  const socket = f.link({ 'watchdog.machine': 'latest' });
  const aDesc = describeLiveKey('watchdog.machine', { scope: 'A' });
  const bDesc = describeLiveKey('watchdog.machine', { scope: 'B' });

  const leaveA = f.store.subscribe(aDesc, () => {});
  const headA = socket.ready(1);
  await flush();
  f.requests[0].resolve({
    ok: true,
    status: 200,
    session: 'operator-1',
    etag: '"a-1"',
    data: {
      epoch: 'a',
      revision: 1,
      items: [
        { key: 'machine', value: { id: 'A', role: 'worker', state: 'online', resource: { cpu_percent: 10 } } },
        { key: 'watchdog', value: { machine: 'A', stage: 'none', restarts_today: 0, policy_acked: false } },
      ],
      meta: { present: true, server_version: '0.9.1' },
    },
  });
  await flush();

  // Telemetry burst + independent watchdog update.
  socket.patch(headA, 1, { upserts: [{ key: 'machine', value: { id: 'A', role: 'worker', state: 'online', resource: { cpu_percent: 55 } } }] });
  socket.patch(headA, 2, { upserts: [{ key: 'watchdog', value: { machine: 'A', stage: 'restart', restarts_today: 1, policy_acked: true, policy_in_force: 2 } }] });
  let snapA = f.store.getSnapshot(aDesc);
  assert.equal(snapA.data.machine.resource.cpu_percent, 55);
  assert.equal(snapA.data.watchdog.restarts_today, 1);
  assert.equal(snapA.data.watchdog.policy_in_force, 2);

  // Switch A -> B -> A.
  leaveA();
  const leaveB = f.store.subscribe(bDesc, () => {});
  socket.ready(1);
  await flush();
  f.requests[1].resolve({
    ok: true,
    status: 200,
    session: 'operator-1',
    etag: '"a-1"',
    data: {
      epoch: 'a',
      revision: 1,
      items: [{ key: 'machine', value: { id: 'B', role: 'monitor', state: 'online' } }],
      meta: { present: true, server_version: '0.9.1' },
    },
  });
  await flush();
  assert.equal(f.store.getSnapshot(bDesc).data.machine.id, 'B');
  leaveB();

  // Back to A: cached stale until replay/snapshot confirms A was deleted while B was open.
  const leaveA2 = f.store.subscribe(aDesc, () => {});
  assert.equal(f.store.getSnapshot(aDesc).status, 'stale');
  const replayA = socket.ready(4, 'a', { replay_from: 3 });
  socket.patch(replayA, 3, {
    removals: ['machine', 'watchdog'],
    meta: { present: false, server_version: '0.9.1' },
  });
  snapA = f.store.getSnapshot(aDesc);
  assert.equal(snapA.status, 'ready');
  assert.equal(snapA.data.present, false);
  assert.equal(snapA.data.machine, null);
  assert.equal(snapA.data.watchdog, null);

  leaveA2();
  f.store.stop();
});

test('policy editor version helper and error classifiers behave as expected', () => {
  assert.equal(
    formatWatchdogEditorYaml({ has_profile: true, version: 4, yaml: 'version: 4\ncaps:\n  restarts_per_day: 3\n' }),
    'version: 5\ncaps:\n  restarts_per_day: 3\n'
  );
  assert.equal(
    formatWatchdogEditorYaml({ has_profile: false, version: 0, yaml: 'version: 1\n' }),
    'version: 1\n'
  );
  assert.equal(isNoBackendError('source_unavailable'), true);
  assert.equal(isNoBackendError('the panel has no backend configured'), true);
  assert.equal(isNoBackendError('HTTP 503'), true);
  assert.equal(isNoBackendError('request_failed'), false);
  assert.equal(isMachineNotFoundError('unknown machine'), true);
  assert.equal(isMachineNotFoundError('source_unavailable'), false);
});
