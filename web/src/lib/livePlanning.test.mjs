import assert from 'node:assert/strict';
import test from 'node:test';
import { createLiveStore } from './liveStore.js';
import { describeLiveKey, liveAdapters } from './liveWire.js';
import { deriveViewStatus, reconcileTopic, registerPlanningAdapters } from './livePlanning.js';

registerPlanningAdapters();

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
        patch(subId, baseRevision, revision, delta, epoch = 'ep1') {
          emit({ type: 'live_patch', id: subId, epoch, base_revision: baseRevision, revision, ...delta });
        },
      };
    },
  };
}

const subFor = (sent, stream) => sent.findLast((m) => m.type === 'live_subscribe' && m.stream === stream);
const reqFor = (requests, pathPrefix) => requests.findLast((r) => r.url.pathname.startsWith(pathPrefix));

test('shared monitor.config entry serves both Projects and Monitor without duplicate fetches', async () => {
  const f = fixture();
  const link = f.link({ 'monitor.config': 'latest' });
  const desc = describeLiveKey('monitor.config', undefined);

  const unsub1 = f.store.subscribe(desc, () => {});
  const unsub2 = f.store.subscribe(desc, () => {});

  const sub = subFor(f.sent, 'monitor.config');
  assert.equal(f.sent.filter((m) => m.type === 'live_subscribe').length, 1);

  link.ready(sub.id, 1);
  await flush();
  assert.equal(f.requests.length, 1);
  const req = reqFor(f.requests, '/api/live/monitor.config');
  req.resolve({
    ok: true,
    status: 200,
    etag: '"ep1-1"',
    session: 'operator-1',
    data: {
      epoch: 'ep1',
      revision: 1,
      items: [{ key: 'config', value: { jobs: [{ id: 'j1', ip: '10.0.0.1' }], agents: [{ id: 'mon1', state: 'online' }], settings: { interval_ms: 1000 } } }],
    },
  });
  await flush();

  const view = f.store.getSnapshot(desc);
  assert.equal(view.status, 'ready');
  assert.equal(view.data.jobs.length, 1);
  assert.equal(view.data.agents.length, 1);
  unsub1();
  unsub2();
});

test('run burst updates maneuver.runs and projects without issuing refresh GETs', async () => {
  const f = fixture();
  const link = f.link({
    projects: 'latest',
    'maneuver.definitions': 'latest',
    'maneuver.runs': 'latest',
    'monitor.config': 'latest',
  });

  const projDesc = describeLiveKey('projects', undefined);
  const defsDesc = describeLiveKey('maneuver.definitions', undefined);
  const runsDesc = describeLiveKey('maneuver.runs', undefined);

  const u1 = f.store.subscribe(projDesc, () => {});
  const u2 = f.store.subscribe(defsDesc, () => {});
  const u3 = f.store.subscribe(runsDesc, () => {});

  const projSub = subFor(f.sent, 'projects');
  const defsSub = subFor(f.sent, 'maneuver.definitions');
  const runsSub = subFor(f.sent, 'maneuver.runs');

  link.ready(projSub.id, 1);
  link.ready(defsSub.id, 1);
  link.ready(runsSub.id, 1);
  await flush();

  reqFor(f.requests, '/api/live/projects').resolve({
    ok: true, status: 200, etag: '"ep1-1"', session: 'operator-1',
    data: {
      epoch: 'ep1', revision: 1,
      items: [
        { key: 'p:p1', value: { id: 'p1', name: 'Proj 1', created_at: '2026-01-01T00:00:00Z' } },
        { key: 't:p1:t1', value: { id: 't1', project_id: 'p1', name: 'T1', maneuver_id: 'm1', status: 'planned', created_at: '2026-01-01T00:00:00Z' } },
      ],
      meta: { active: null },
    },
  });
  reqFor(f.requests, '/api/live/maneuver.definitions').resolve({
    ok: true, status: 200, etag: '"ep1-1"', session: 'operator-1',
    data: { epoch: 'ep1', revision: 1, items: [{ key: 'm1', value: { id: 'm1', name: 'Maneuver 1' } }] },
  });
  reqFor(f.requests, '/api/live/maneuver.runs').resolve({
    ok: true, status: 200, etag: '"ep1-1"', session: 'operator-1',
    data: { epoch: 'ep1', revision: 1, items: [], meta: { order: [] } },
  });
  await flush();

  const initialRequests = f.requests.length;
  assert.equal(initialRequests, 3);

  // Burst of run frames + project start + terminal lock release.
  const runBase = { run_id: 'r1', maneuver_id: 'm1', name: 'Maneuver 1', created_at: '2026-01-01T00:01:00Z' };
  link.patch(runsSub.id, 1, 2, { upserts: [{ key: 'r1', value: { ...runBase, state: 'preparing', agents: { w1: { state: 'pending' } } } }], meta: { order: ['r1'] } });
  link.patch(projSub.id, 1, 2, {
    upserts: [{ key: 't:p1:t1', value: { id: 't1', project_id: 'p1', name: 'T1', maneuver_id: 'm1', maneuver_run_id: 'r1', status: 'running', created_at: '2026-01-01T00:00:00Z' } }],
    meta: { active: { project_id: 'p1', project_name: 'Proj 1', test_id: 't1', test_name: 'T1', maneuver_run_id: 'r1' } },
  });
  link.patch(runsSub.id, 2, 3, { upserts: [{ key: 'r1', value: { ...runBase, state: 'committed', agents: { w1: { state: 'ready' } } } }] });
  link.patch(runsSub.id, 3, 4, { upserts: [{ key: 'r1', value: { ...runBase, state: 'running', agents: { w1: { state: 'running' } } } }] });
  link.patch(runsSub.id, 4, 5, { upserts: [{ key: 'r1', value: { ...runBase, state: 'completed', agents: { w1: { state: 'completed' } } } }] });
  link.patch(projSub.id, 2, 3, {
    upserts: [{ key: 't:p1:t1', value: { id: 't1', project_id: 'p1', name: 'T1', maneuver_id: 'm1', maneuver_run_id: 'r1', status: 'completed', outcome: 'completed', created_at: '2026-01-01T00:00:00Z' } }],
    meta: { active: null },
  });
  await flush();

  // Zero additional HTTP GETs issued during the burst!
  assert.equal(f.requests.length, initialRequests);
  const runsView = f.store.getSnapshot(runsDesc);
  const projView = f.store.getSnapshot(projDesc);
  assert.equal(runsView.data.runs[0].state, 'completed');
  assert.equal(projView.data.active, null);
  assert.equal(projView.data.projects[0].tests[0].status, 'completed');

  u1(); u2(); u3();
});

test('reconnect during test transition recovers coherent terminal row and nil lock', async () => {
  const f = fixture();
  const link1 = f.link({ projects: 'latest' });
  const projDesc = describeLiveKey('projects', undefined);
  const unsub = f.store.subscribe(projDesc, () => {});
  const sub1 = subFor(f.sent, 'projects');
  link1.ready(sub1.id, 1, 'ep1');
  await flush();
  reqFor(f.requests, '/api/live/projects').resolve({
    ok: true, status: 200, etag: '"ep1-1"', session: 'operator-1',
    data: {
      epoch: 'ep1', revision: 1,
      items: [
        { key: 'p:p1', value: { id: 'p1', name: 'P1', created_at: '2026-01-01T00:00:00Z' } },
        { key: 't:p1:t1', value: { id: 't1', project_id: 'p1', name: 'T1', maneuver_id: 'm1', status: 'running', created_at: '2026-01-01T00:00:00Z' } },
      ],
      meta: { active: { project_id: 'p1', test_id: 't1', test_name: 'T1' } },
    },
  });
  await flush();
  assert.equal(f.store.getSnapshot(projDesc).data.active.test_id, 't1');

  // Disconnect mid-transition -> stale retains last known running state.
  link1.disconnect();
  assert.equal(f.store.getSnapshot(projDesc).status, 'stale');
  assert.equal(f.store.getSnapshot(projDesc).data.active.test_id, 't1');

  // Reconnect with replay from rev 1 to rev 2 where test completed and lock released.
  const link2 = f.link({ projects: 'latest' });
  const sub2 = subFor(f.sent, 'projects');
  link2.ready(sub2.id, 2, 'ep1', { replay_from: 1 });
  link2.patch(sub2.id, 1, 2, {
    upserts: [{ key: 't:p1:t1', value: { id: 't1', project_id: 'p1', name: 'T1', maneuver_id: 'm1', status: 'completed', created_at: '2026-01-01T00:00:00Z' } }],
    meta: { active: null },
  }, 'ep1');
  await flush();

  const recovered = f.store.getSnapshot(projDesc);
  assert.equal(recovered.status, 'ready');
  assert.equal(recovered.data.active, null);
  assert.equal(recovered.data.projects[0].tests[0].status, 'completed');
  unsub();
});

test('reconcileTopic skips GET when patch already arrived and fences older in-flight GETs', async () => {
  const f = fixture();
  const link = f.link({ 'baseline.items': 'latest' });
  const desc = describeLiveKey('baseline.items', undefined);
  const unsub = f.store.subscribe(desc, () => {});
  const sub = subFor(f.sent, 'baseline.items');
  link.ready(sub.id, 1);
  await flush();
  reqFor(f.requests, '/api/live/baseline.items').resolve({
    ok: true, status: 200, etag: '"ep1-1"', session: 'operator-1',
    data: { epoch: 'ep1', revision: 1, items: [] },
  });
  await flush();

  // Case 1: patch already delivered b1 -> reconcileTopic issues zero GETs.
  link.patch(sub.id, 1, 2, { upserts: [{ key: 'b1', value: { id: 'b1', name: 'B1', updated_at: 't2' } }] });
  await flush();
  const reqCountBefore = f.requests.length;
  await reconcileTopic(f.store, 'baseline.items', () => f.store.refresh(desc), (d) =>
    Boolean(d?.items?.some((it) => it.id === 'b1' && it.updated_at === 't2'))
  );
  assert.equal(f.requests.length, reqCountBefore);

  // Case 2: an older in-flight refresh resolves without b2 -> reconcileTopic fences it and fetches post-mutation cut.
  const olderRefresh = f.store.refresh(desc);
  await flush();
  const oldReq = f.requests.at(-1);

  const reconcilePromise = reconcileTopic(f.store, 'baseline.items', () => f.store.refresh(desc), (d) =>
    Boolean(d?.items?.some((it) => it.id === 'b2'))
  );
  // Resolve the older GET with rev 2 (no b2 yet).
  oldReq.resolve({ ok: true, status: 304, session: 'operator-1' });
  await olderRefresh;
  await flush();

  // reconcileTopic sees b2 still absent and issues a fresh GET that returns rev 3 with b2.
  assert.equal(f.requests.length, reqCountBefore + 2);
  f.requests.at(-1).resolve({
    ok: true, status: 200, etag: '"ep1-3"', session: 'operator-1',
    data: {
      epoch: 'ep1', revision: 3,
      items: [
        { key: 'b1', value: { id: 'b1', name: 'B1', updated_at: 't2' } },
        { key: 'b2', value: { id: 'b2', name: 'B2', updated_at: 't3' } },
      ],
    },
  });
  await reconcilePromise;
  assert.equal(f.store.getSnapshot(desc).data.items.length, 2);
  unsub();
});

test('old-server fallback uses legacy endpoints and derives view status cleanly', async () => {
  const f = fixture();
  f.link(null); // legacy server hello without live capabilities

  const projDesc = describeLiveKey('projects', undefined);
  const runsDesc = describeLiveKey('maneuver.runs', undefined);
  const defsDesc = describeLiveKey('maneuver.definitions', undefined);
  const baseDesc = describeLiveKey('baseline.items', undefined);

  const u1 = f.store.subscribe(projDesc, () => {});
  const u2 = f.store.subscribe(runsDesc, () => {});
  const u3 = f.store.subscribe(defsDesc, () => {});
  const u4 = f.store.subscribe(baseDesc, () => {});
  await flush();

  assert.deepEqual(
    f.requests.map((r) => r.url.pathname).sort(),
    ['/api/baseline', '/api/maneuvers', '/api/maneuvers/runs', '/api/projects']
  );

  reqFor(f.requests, '/api/projects').resolve({
    ok: true, status: 200, data: { projects: [{ id: 'p1', name: 'P1', tests: [] }], active: null },
  });
  reqFor(f.requests, '/api/maneuvers/runs').resolve({
    ok: true, status: 200, data: { runs: [] },
  });
  reqFor(f.requests, '/api/maneuvers').resolve({
    ok: true, status: 200, data: { maneuvers: [{ id: 'm1', name: 'M1' }] },
  });
  reqFor(f.requests, '/api/baseline').resolve({
    ok: false, status: 503, data: { error: 'the baseline library is not configured on this server' },
  });
  await flush();

  assert.equal(f.store.getSnapshot(projDesc).data.legacy, true);
  assert.equal(f.store.getSnapshot(defsDesc).data.maneuvers.length, 1);

  const baseStatus = deriveViewStatus(f.store.getSnapshot(baseDesc), 'baseline items');
  assert.equal(baseStatus.noBackend, true);
  assert.equal(baseStatus.loading, false);
  assert.equal(baseStatus.error, '');

  const staleStatus = deriveViewStatus({ data: { projects: [] }, status: 'stale', error: null }, 'projects');
  assert.equal(staleStatus.noBackend, false);
  assert.equal(staleStatus.loading, false);
  assert.equal(staleStatus.error, '');

  // Legacy maneuver WS frame updates runs without issuing a GET.
  const beforeEventReqs = f.requests.length;
  f.store.onMessage(1, { type: 'maneuver', maneuver: { run_id: 'r-leg', state: 'running', created_at: '2026-01-01T00:00:00Z' } });
  await flush();
  assert.equal(f.requests.length, beforeEventReqs);
  assert.equal(f.store.getSnapshot(runsDesc).data.runs[0].run_id, 'r-leg');

  u1(); u2(); u3(); u4();
});
