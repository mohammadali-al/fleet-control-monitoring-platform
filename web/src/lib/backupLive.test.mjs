import assert from 'node:assert/strict';
import test from 'node:test';
import { createLiveStore } from './liveStore.js';
import { describeLiveKey } from './liveWire.js';
import {
  backupComparisonStateKey,
  backupJobId,
  createBackupDiffController,
  createBackupRunTracker,
  formatJobCompletionStatus,
  formatScheduledCompletionStatus,
  isBackupNoBackendError,
  reconcileBackupRuns,
  recordSubmittedJob,
  registerBackupAdapters,
} from './backupLive.js';

registerBackupAdapters();

const flush = () => new Promise((resolve) => setImmediate(resolve));

function storeFixture({ visible = true } = {}) {
  let time = 0;
  let id = 0;
  const timers = new Map();
  const requests = [];
  const sent = [];
  const store = createLiveStore({
    request(url, options) {
      return new Promise((resolve) =>
        requests.push({ url: new URL(url, 'http://fixture'), options, resolve })
      );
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
      else if (streams !== undefined) {
        emit({ type: 'hello', live: { version: 1, streams, session, heartbeat_ms: 5000 } });
      }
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

test('backup.status uses live push + 30s safety cadence on supported servers and legacy fallback on old servers', async () => {
  const f = storeFixture();
  const desc = describeLiveKey('backup.status');
  const unsub = f.store.subscribe(desc, () => {});
  const link = f.link({ 'backup.status': 'latest' });
  const head = link.readyFor('backup.status', '', 1);
  await flush();

  assert.equal(f.requests.length, 1);
  assert.equal(f.requests[0].url.pathname, '/api/live/backup.status');
  f.requests[0].resolve({
    ok: true,
    status: 200,
    etag: '"e1-1"',
    session: 'operator-1',
    data: {
      epoch: 'e1',
      revision: 1,
      items: [
        { key: 'config', value: { configured: true, server: { host: '10.0.0.5', user: 'bk' }, set: ['ca'], suggested: { enabled: false, hour: 2, minute: 30 } } },
        { key: 'schedule', value: { enabled: false, hour: 2, minute: 30, text: 'daily at 02:30' } },
      ],
    },
  });
  await flush();

  const view = f.store.getSnapshot(desc);
  assert.equal(view.status, 'ready');
  assert.equal(view.data.configured, true);
  assert.equal(view.data.legacy, undefined);

  // 14 seconds pass (old 2s poll would have issued 7 GETs) -> zero extra HTTP requests.
  await f.advance(14_000);
  assert.equal(f.requests.length, 1);

  // Push update arrives with running job -> still zero extra HTTP requests.
  link.patch(head, 1, {
    upserts: [{ key: 'job', value: { id: 'r-1', kind: 'backup', state: 'running', uploaded: 0, bytes: 0 } }],
  });
  await flush();
  assert.equal(f.store.getSnapshot(desc).data.job.id, 'r-1');
  assert.equal(f.requests.length, 1);

  // Server heartbeats keep socket alive across the 30s safety cadence.
  link.emit({ type: 'live_heartbeat', heads: [{ id: head.id, epoch: head.epoch, revision: 2 }] });
  await f.advance(10_000);
  link.emit({ type: 'live_heartbeat', heads: [{ id: head.id, epoch: head.epoch, revision: 2 }] });
  await f.advance(10_000);
  assert.equal(f.requests.length, 2);
  assert.equal(f.requests[1].options.etag, '"e1-1"');
  f.requests[1].resolve({ ok: false, status: 304, session: 'operator-1' });
  await flush();
  unsub();

  // Legacy server falls back to /api/backup.
  const lf = storeFixture();
  const lUnsub = lf.store.subscribe(desc, () => {});
  lf.link(null);
  await flush();
  assert.equal(lf.requests.length, 1);
  assert.equal(lf.requests[0].url.pathname, '/api/backup');
  lf.requests[0].resolve({
    ok: true,
    status: 200,
    data: { configured: true, server: { host: '10.0.0.5', user: 'bk' }, set: ['ca'], schedule: { enabled: false, hour: 2, minute: 30 } },
  });
  await flush();
  assert.equal(lf.store.getSnapshot(desc).data.legacy, true);
  assert.equal(lf.store.getSnapshot(desc).data.configured, true);
  lUnsub();
});

test('POST overtaken by fast completion and consecutive run does not roll back status or trigger duplicate comparison', () => {
  const tracker = createBackupRunTracker();
  const base = {
    configured: true,
    server: { host: '10.0.0.5', user: 'bk', added_at: '2026-12-01T00:00:00Z' },
    job: { id: 'old-0', kind: 'backup', state: 'done', uploaded: 1, bytes: 10 },
    lastJob: { id: 'old-0', kind: 'backup', state: 'done', uploaded: 1, bytes: 10 },
    lastBackup: { id: 'old-0', ok: true, uploaded: 1, bytes: 10 },
    recentJobs: [{ id: 'old-0', kind: 'backup', state: 'done' }],
  };

  // Initial snapshot marks historical old-0 without firing completion alert.
  const initRes = reconcileBackupRuns(tracker, base);
  assert.equal(initRes.newlyCompletedJobs.length, 0);
  assert.equal(initRes.newlyCompletedScheduled, null);

  // Fast run r-1 finishes AND r-2 starts before POST /api/backup/run response for r-1 returns!
  const afterFastAndR2 = {
    ...base,
    job: { id: 'r-2', kind: 'import', state: 'running' },
    lastJob: { id: 'r-1', kind: 'backup', state: 'done', summary: '3 uploaded' },
    lastBackup: { id: 'r-1', ok: true, uploaded: 3, bytes: 300 },
    recentJobs: [
      { id: 'old-0', kind: 'backup', state: 'done' },
      { id: 'r-1', kind: 'backup', state: 'done', summary: '3 uploaded' },
    ],
  };
  const pushRes = reconcileBackupRuns(tracker, afterFastAndR2);
  assert.equal(pushRes.newlyCompletedJobs.length, 1);
  assert.equal(pushRes.newlyCompletedJobs[0].id, 'r-1');
  // Correlated lastBackup.id === r-1 must NOT fire a duplicate scheduled completion.
  assert.equal(pushRes.newlyCompletedScheduled, null);
  assert.equal(pushRes.effectiveJob.id, 'r-2');

  // Late POST response for r-1 arrives now with stale state="running".
  const postRes = recordSubmittedJob(tracker, { id: 'r-1', kind: 'backup', state: 'running' }, afterFastAndR2);
  assert.equal(postRes.stale, true);
  assert.equal(postRes.accepted, false);

  // Replay of the exact same snapshot does not trigger any duplicate completion.
  const replayRes = reconcileBackupRuns(tracker, afterFastAndR2);
  assert.equal(replayRes.newlyCompletedJobs.length, 0);
  assert.equal(replayRes.newlyCompletedScheduled, null);
  assert.equal(replayRes.effectiveJob.id, 'r-2');
});

test('reconnect across completion recovers completed job even when newer job is running, and scheduled runs correlate cleanly', () => {
  const tracker = createBackupRunTracker();
  const base = {
    configured: true,
    server: { host: '10.0.0.5', user: 'bk', added_at: '2026-12-01T00:00:00Z' },
    job: { id: 'r-10', kind: 'backup', state: 'running' },
    lastJob: null,
    lastBackup: null,
    recentJobs: [],
  };
  reconcileBackupRuns(tracker, base);

  // Disconnect and reconnect after r-10 finished, r-11 also finished, and r-12 is running.
  const reconnected = {
    ...base,
    job: { id: 'r-12', kind: 'backup', state: 'running' },
    lastJob: { id: 'r-11', kind: 'backup', state: 'failed', error: 'dial failed' },
    lastBackup: { id: 'r-11', ok: false, failed: 1 },
    recentJobs: [
      { id: 'r-10', kind: 'backup', state: 'done', summary: '2 uploaded' },
      { id: 'r-11', kind: 'backup', state: 'failed', error: 'dial failed' },
    ],
  };
  const recRes = reconcileBackupRuns(tracker, reconnected);
  assert.deepEqual(recRes.newlyCompletedJobs.map((j) => j.id), ['r-10', 'r-11']);
  assert.equal(recRes.newlyCompletedScheduled, null);
  assert.equal(recRes.effectiveJob.id, 'r-12');
  assert.equal(formatJobCompletionStatus(recRes.newlyCompletedJobs[1]).kind, 'danger');

  // Standalone scheduled backup completion updates lastBackup with new ID -> triggers scheduled completion once.
  const scheduled = {
    ...reconnected,
    job: { id: 'r-12', kind: 'backup', state: 'done', summary: '1 uploaded' },
    lastJob: { id: 'r-12', kind: 'backup', state: 'done', summary: '1 uploaded' },
    lastBackup: { id: 'sched-99', ok: true, uploaded: 4, bytes: 400 },
    recentJobs: [
      ...reconnected.recentJobs,
      { id: 'r-12', kind: 'backup', state: 'done', summary: '1 uploaded' },
    ],
  };
  const schedRes = reconcileBackupRuns(tracker, scheduled);
  assert.deepEqual(schedRes.newlyCompletedJobs.map((j) => j.id), ['r-12']);
  assert.equal(schedRes.newlyCompletedScheduled?.id, 'sched-99');
  assert.equal(formatScheduledCompletionStatus(schedRes.newlyCompletedScheduled).kind, 'ok');
});

test('diff controller fences superseding requests and server config changes, and coalesces matching initial+completion state', async () => {
  const calls = [];
  let state = { diff: null, diffLoading: false, diffError: '', reach: null };
  const ctrl = createBackupDiffController({
    fetchDiff(signal) {
      return new Promise((resolve) => calls.push({ signal, resolve }));
    },
    onState(patch) {
      state = { ...state, ...patch };
    },
  });

  const srvA = {
    configured: true,
    server: { host: '10.0.0.1', user: 'bk', added_at: '2026-12-01T00:00:00Z' },
    lastBackup: { id: 'r-1', ok: true },
    job: { id: 'r-1', kind: 'backup', state: 'done' },
  };
  const planA = ctrl.syncConfig(srvA);
  assert.equal(planA.shouldInitialCompare, true);

  // Initial comparison starts.
  const pInitial = ctrl.requestDiff({ explicit: false, stateKey: planA.stateKey });
  assert.equal(calls.length, 1);
  assert.equal(state.diffLoading, true);

  // Completion comparison for the EXACT same stateKey coalesces with the in-flight initial comparison!
  const pCoalesced = ctrl.requestDiff({ explicit: false, stateKey: planA.stateKey });
  assert.equal(pCoalesced, pInitial);
  assert.equal(calls.length, 1);

  // Explicit Recompute supersedes request #1.
  const pExplicit = ctrl.requestDiff({ explicit: true });
  assert.equal(calls.length, 2);
  assert.equal(calls[0].signal.aborted, true);

  // Stale response #1 arrives late -> must be ignored!
  calls[0].resolve({ ok: true, data: { in_sync: false, pending_bytes: 999 } });
  await pInitial;
  assert.equal(state.diff, null);
  assert.equal(state.diffLoading, true);

  // Request #2 resolves -> applied!
  calls[1].resolve({ ok: true, data: { in_sync: true, pending_bytes: 0 } });
  await pExplicit;
  assert.equal(state.diffLoading, false);
  assert.equal(state.diff.in_sync, true);
  assert.equal(state.reach, 'ok');

  // Start request #3 (explicit), then change server config to srvB while #3 is in flight -> #3 aborted & fenced!
  const p3 = ctrl.requestDiff({ explicit: true });
  assert.equal(calls.length, 3);
  const srvB = {
    configured: true,
    server: { host: '10.0.0.2', user: 'bk2', added_at: '2026-12-01T01:00:00Z' },
    lastBackup: null,
    job: null,
  };
  const planB = ctrl.syncConfig(srvB);
  assert.equal(planB.shouldInitialCompare, true);
  assert.equal(calls[2].signal.aborted, true);
  assert.equal(state.diff, null);

  // Late response #3 for srvA cannot pollute srvB!
  calls[2].resolve({ ok: true, data: { in_sync: false, pending_bytes: 777 } });
  await p3;
  assert.equal(state.diff, null);

  // applyServerAdded populates diff directly and skips redundant initial comparison.
  ctrl.applyServerAdded({
    server: srvB.server,
    diff: { in_sync: false, pending_bytes: 123 },
  }, srvB);
  assert.equal(state.diff.pending_bytes, 123);
  assert.equal(state.reach, 'ok');
  assert.equal(ctrl.syncConfig(srvB).shouldInitialCompare, false);
  assert.equal(isBackupNoBackendError('source_unavailable'), true);
  assert.equal(backupJobId({ kind: 'backup', started: 't1' }), 'legacy:backup:t1');
  assert.ok(backupComparisonStateKey(srvA));
  ctrl.destroy();
});
