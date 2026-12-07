import {
  APPEND_TAIL, MAX_FRAME_BYTES, MAX_ITEMS, MAX_STATE_BYTES,
  isRevision, validItems, readLiveSnapshot, requestLive, rowBytes,
} from './liveWire.js';

const SAFETY_MS = 30_000;
const READY_MS = 4_000;
const HELLO_MS = 8_000;
const REQUEST_MS = 20_000;
const CACHE_MS = 120_000;
const MAX_ACTIVE = 16;
const MAX_CACHED = 24;
const MAX_BUFFER_BYTES = 1024 * 1024;
const MAX_BUFFER_FRAMES = 64;
const MAX_LEGACY_TOUCHES = 4096;
const NEVER = Infinity;

export const initialLiveState = Object.freeze({ data: undefined, status: 'loading', error: null });
export const disabledLiveState = Object.freeze({ data: undefined, status: 'disabled', error: null });
export const unsupportedLiveState = Object.freeze({
  data: undefined, status: 'unavailable', error: 'unsupported_scope',
});
const capacityState = Object.freeze({ data: undefined, status: 'unavailable', error: 'subscription_limit' });

// One instance belongs to the EventsProvider and its authenticated session.
// The injected clock and transport also allow races to be tested without sleeps.
export function createLiveStore({
  request = requestLive, now = Date.now, random = Math.random,
  setTimer = setTimeout, clearTimer = clearTimeout, isVisible = () => true,
} = {}) {
  const entries = new Map();
  const subscriptions = new Map();
  let socket = null;
  let session;
  let timer;
  let timerAt = NEVER;
  let nextID = 0;
  let running = false;

  function publish(entry, status, error = null, ...values) {
    const data = values.length ? values[0] : entry.view.data;
    if (status === entry.view.status && error === entry.view.error && data === entry.view.data) return;
    entry.view = { data, status, error };
    for (const listener of entry.listeners) listener();
  }

  function stale(entry, error = null) {
    publish(entry, entry.view.data === undefined ? (error ? 'unavailable' : 'loading') : 'stale', error);
  }

  function present(entry, status, error = null) {
    const data = entry.adapter?.present
      ? entry.adapter.present(entry.rows, entry.meta, {
        baseline: entry.baseline,
        baselineCursor: entry.baselineCursor,
        cursor: entry.cursor,
        historyLost: entry.historyLost,
      })
      : { ...entry.meta, items: Array.from(entry.rows, ([key, value]) => ({ key, value })), cursor: entry.cursor };
    publish(entry, entry.historyLost && status === 'ready' ? 'stale' : status,
      error ?? (entry.historyLost ? 'history_expired' : null), data);
  }

  function cancel(entry) {
    entry.generation++;
    const task = entry.task;
    entry.task = null;
    task?.controller.abort();
  }

  function send(message) {
    if (!socket?.hello?.live) return false;
    return socket.send(message);
  }

  function unsubscribe(entry) {
    if (!entry.sub) return;
    const { id } = entry.sub;
    entry.sub = null;
    subscriptions.delete(id);
    send({ type: 'live_unsubscribe', id });
  }

  function jitter() {
    return SAFETY_MS * (0.9 + random() * 0.2);
  }

  function retry(entry) {
    entry.failures = Math.min(entry.failures + 1, 4);
    entry.retryAt = now() + 500 * 2 ** entry.failures * (0.8 + random() * 0.4);
  }

  function retrySubscription(entry, reason) {
    cancel(entry);
    unsubscribe(entry);
    stale(entry, reason);
    entry.replay = reason !== 'invalid_patch' && reason !== 'history_expired';
    retry(entry);
    schedule();
  }

  function startSubscription(entry) {
    if (entry.sub || socket?.hello?.streams[entry.stream] !== entry.kind) return;
    const id = `s${++nextID}`;
    const sub = {
      id, deadline: now() + READY_MS, head: null, buffer: [], bytes: 0,
      replayTarget: null, ack: 0, bootstrapped: false,
    };
    entry.sub = sub;
    subscriptions.set(id, entry);
    const cursor = entry.replay && entry.epoch && entry.revision !== null
      ? { epoch: entry.epoch, revision: entry.revision }
      : {};
    if (!send({ type: 'live_subscribe', id, stream: entry.stream, scope: entry.scope, ...cursor })) {
      disconnect(socket?.id);
    }
  }

  function activate(entry) {
    cancel(entry);
    unsubscribe(entry);
    entry.retryAt = NEVER;
    entry.safetyAt = NEVER;
    entry.provisionalAt = NEVER;
    entry.failures = 0;
    stale(entry);
    const hello = socket?.hello;
    if (!hello) {
      entry.provisionalAt = now() + READY_MS;
    } else if (hello.streams[entry.stream] !== undefined) {
      const kind = hello.streams[entry.stream];
      if (entry.kind && entry.kind !== kind) discardData(entry);
      entry.kind = kind;
      entry.mode = 'live';
      startSubscription(entry);
    } else if (entry.adapter?.legacy) {
      entry.mode = 'legacy';
      load(entry);
    } else {
      entry.mode = 'unsupported';
      discardData(entry);
      publish(entry, 'unavailable', 'unsupported_stream');
    }
  }

  function discardData(entry) {
    entry.rows = new Map();
    entry.rowBytes = 0;
    entry.meta = undefined;
    entry.cursor = '';
    entry.baseline = (entry.baseline ?? 0) + 1;
    entry.baselineCursor = '';
    entry.epoch = null;
    entry.revision = null;
    entry.etag = null;
    entry.dataSession = null;
    entry.historyLost = false;
    entry.skipAfter = false;
    publish(entry, 'loading', null, undefined);
  }

  function requestIsCurrent(entry, task) {
    return entry.listeners.size > 0 && entry.task === task &&
      entry.generation === task.generation && socket?.id === task.socketID &&
      !task.controller.signal.aborted;
  }

  function load(entry, { provisional = false } = {}) {
    if (entry.task) return entry.task.promise;
    if (!entry.listeners.size || entry.mode === 'unsupported') return Promise.resolve();
    const versioned = entry.mode === 'live';
    if (!versioned && !entry.adapter?.legacy) {
      if (provisional) stale(entry, 'events_unavailable');
      return Promise.resolve();
    }
    const task = {
      generation: entry.generation, socketID: socket?.id, controller: new AbortController(),
      sub: entry.sub?.head ? entry.sub : null,
      session: versioned ? (socket?.hello?.session ?? session) : undefined,
      after: entry.kind === 'append' && !entry.skipAfter ? entry.cursor : '',
      touches: new Map(), overflow: false, deadline: now() + REQUEST_MS, provisional,
    };
    task.etag = entry.epoch && (!task.sub || task.sub.bootstrapped)
      ? entry.etag
      : undefined;
    entry.task = task;
    entry.retryAt = NEVER;
    entry.safetyAt = NEVER;
    task.promise = Promise.resolve().then(async () => {
      if (!requestIsCurrent(entry, task)) return;
      let reply;
      try {
        reply = versioned
          ? await readLiveSnapshot(request, entry, task)
          : await request(entry.adapter.legacy.url(entry.scope), {
            signal: task.controller.signal, maxBytes: MAX_STATE_BYTES,
          });
      } catch {
        reply = { error: 'request_failed' };
      }
      if (!requestIsCurrent(entry, task)) return;
      entry.task = null;
      entry.safetyAt = now() + jitter();
      if (versioned) finishLive(entry, task, reply);
      else finishLegacy(entry, task, reply);
      schedule();
    });
    schedule();
    return task.promise;
  }

  function failure(entry, error, status) {
    if (status === 401 || status === 403) discardData(entry);
    stale(entry, error || (status ? `HTTP ${status}` : 'request_failed'));
    retry(entry);
  }

  function finishLive(entry, task, reply) {
    if (reply?.error === 'session_changed') {
      discardData(entry);
      stale(entry, 'session_changed');
      stall();
      return;
    }
    const sub = task.sub;
    if (reply?.status === 304 && task.etag && (!task.session || task.session === reply.session)) {
      entry.failures = 0;
      if (!task.provisional) publish(entry, entry.historyLost ? 'stale' : 'ready',
        entry.historyLost ? 'history_expired' : null);
      return;
    }
    if (reply?.status === 410 && task.after && reply.error === 'history_expired') {
      entry.historyLost = true;
      entry.skipAfter = true;
      stale(entry, 'history_expired');
      load(entry, { provisional: task.provisional });
      return;
    }
    if (!reply?.items) {
      failure(entry, reply?.error, reply?.status);
      return;
    }
    if (sub && (reply.epoch !== sub.head.epoch || (!sub.bootstrapped && reply.revision < sub.readyRevision))) {
      retrySubscription(entry, 'snapshot_epoch_or_revision_changed');
      return;
    }
    if (entry.epoch === reply.epoch && entry.revision > reply.revision) {
      entry.failures = 0;
      if (!task.provisional && sub?.bootstrapped) {
        publish(entry, entry.historyLost ? 'stale' : 'ready', entry.historyLost ? 'history_expired' : null);
      }
      return;
    }
    entry.failures = 0;
    entry.dataSession = reply.session;
    entry.skipAfter = false;
    if (entry.kind === 'append' && task.after) {
      changeRows(entry, reply.items, true);
    } else {
      if (entry.kind === 'append') {
        entry.baseline = (entry.baseline ?? 0) + 1;
        entry.baselineCursor = reply.cursor ?? '';
      }
      replaceRows(entry, reply.items, entry.kind === 'append');
    }
    entry.meta = reply.meta;
    entry.cursor = reply.cursor ?? '';
    entry.epoch = reply.epoch;
    entry.revision = reply.revision;
    entry.etag = reply.etag;
    if (sub) {
      sub.bootstrapped = true;
      const buffer = sub.buffer;
      sub.buffer = [];
      sub.bytes = 0;
      for (const patch of buffer) {
        if (!apply(entry, patch)) {
          retrySubscription(entry, 'patch_gap');
          return;
        }
      }
      sub.replayTarget = null;
    }
    present(entry, task.provisional ? 'stale' : 'ready');
    if (sub) acknowledge(entry);
  }

  function finishLegacy(entry, task, reply) {
    const projected = reply?.ok && entry.adapter.legacy.snapshot(reply.data);
    if (!projected) {
      failure(entry, reply?.data?.error, reply?.status);
      return;
    }
    entry.epoch = null;
    entry.revision = null;
    entry.etag = null;
    entry.meta = projected.meta;
    if (!task.overflow) {
      for (const [key, touch] of task.touches) {
        if (touch.value === undefined) projected.rows.delete(key);
        else projected.rows.set(key, touch.value);
      }
      if (replaceRows(entry, projected.rows)) {
        entry.failures = 0;
        present(entry, task.provisional ? 'stale' : 'ready');
        return;
      }
    }
    // The row snapshot is unprovable after touch overflow. Its independent
    // fetch-owned fields can still advance during continuous row traffic.
    present(entry, 'stale', 'legacy_touch_limit');
    retry(entry);
  }

  function legacyEvent(entry, frame) {
    const touch = entry.adapter.legacy.event(frame, entry.scope);
    if (!touch) return;
    const task = entry.task;
    if (task && !task.overflow) {
      task.touches.set(touch.key, touch);
      if (task.touches.size > MAX_LEGACY_TOUCHES) {
        task.overflow = true;
        task.touches.clear();
      }
    }
    if (!changeRows(entry, new Map([[touch.key, touch.value]]))) {
      stale(entry, 'legacy_row_limit');
      retry(entry);
      return;
    }
    present(entry, entry.view.status === 'ready' ? 'ready' : 'stale', entry.view.error);
  }

  function replaceRows(entry, rows, append = false) {
    let bytes = 0;
    for (const [key, value] of rows) bytes += rowBytes(key, value);
    if (!append && (rows.size > MAX_ITEMS || bytes > MAX_STATE_BYTES)) return false;
    entry.rows = rows;
    entry.rowBytes = bytes;
    if (append) trimAppend(entry);
    return true;
  }

  function changeRows(entry, changes, append = false) {
    let size = entry.rows.size;
    let bytes = entry.rowBytes;
    for (const [key, value] of changes) {
      if (entry.rows.has(key)) {
        bytes -= rowBytes(key, entry.rows.get(key));
        size--;
      }
      if (value !== undefined) {
        bytes += rowBytes(key, value);
        size++;
      }
    }
    if (!append && (size > MAX_ITEMS || bytes > MAX_STATE_BYTES)) return false;
    for (const [key, value] of changes) {
      if (value === undefined) entry.rows.delete(key);
      else entry.rows.set(key, value);
    }
    entry.rowBytes = bytes;
    if (append) trimAppend(entry);
    return true;
  }

  function trimAppend(entry) {
    while (entry.rows.size > APPEND_TAIL || entry.rowBytes > MAX_STATE_BYTES) {
      const key = entry.rows.keys().next().value;
      entry.rowBytes -= rowBytes(key, entry.rows.get(key));
      entry.rows.delete(key);
    }
  }

  function apply(entry, patch) {
    if (patch.revision <= entry.revision) return true;
    if (patch.base_revision !== entry.revision) return false;
    if (entry.kind === 'append') {
      changeRows(entry, new Map(patch.append.map(({ key, value }) => [key, value])), true);
      entry.cursor = patch.cursor;
    } else {
      const changes = new Map((patch.removals ?? []).map((key) => [key, undefined]));
      for (const { key, value } of patch.upserts ?? []) changes.set(key, value);
      if (!changeRows(entry, changes)) return false;
    }
    if (patch.meta !== undefined) entry.meta = patch.meta;
    entry.revision = patch.revision;
    // Keep the last HTTP validator: a patch is not an HTTP representation we
    // have revalidated, and a safety request still checks fetch-owned fields.
    return true;
  }

  function acknowledge(entry) {
    const sub = entry.sub;
    if (!sub?.bootstrapped || entry.epoch !== sub.head.epoch) return;
    const revision = Math.min(entry.revision, sub.head.revision);
    if (revision > sub.ack) {
      sub.ack = revision;
      if (!send({ type: 'live_ack', id: sub.id, epoch: entry.epoch, revision })) disconnect(socket?.id);
    }
  }

  function ready(entry, frame) {
    const sub = entry.sub;
    if (sub.head || typeof frame.epoch !== 'string' || !frame.epoch || !isRevision(frame.revision)) {
      retrySubscription(entry, 'invalid_ready');
      return;
    }
    cancel(entry);
    const replay = frame.replay_from !== undefined;
    if (replay && (!isRevision(frame.replay_from) || frame.replay_from > frame.revision ||
        frame.replay_from !== entry.revision || frame.epoch !== entry.epoch)) {
      retrySubscription(entry, 'invalid_patch');
      return;
    }
    sub.head = { epoch: frame.epoch, revision: replay ? frame.replay_from : frame.revision };
    sub.readyRevision = frame.revision;
    sub.deadline = NEVER;
    if (replay) {
      sub.bootstrapped = true;
      sub.replayTarget = frame.revision;
      entry.safetyAt = now() + jitter();
      entry.failures = 0;
      if (entry.revision >= sub.replayTarget) {
        sub.replayTarget = null;
        present(entry, 'ready');
      }
    } else {
      load(entry);
    }
  }

  function patch(entry, frame, bytes) {
    const sub = entry.sub;
    if (!sub.head || frame.epoch !== sub.head.epoch || !isRevision(frame.revision)) {
      retrySubscription(entry, 'patch_epoch_changed');
      return;
    }
    if (frame.revision <= sub.head.revision) {
      acknowledge(entry);
      return;
    }
    if (frame.base_revision !== sub.head.revision || frame.revision !== frame.base_revision + 1) {
      retrySubscription(entry, 'patch_gap');
      return;
    }
    const valid = entry.kind === 'append'
      ? validItems(frame.append) && frame.append.length > 0 && frame.cursor === frame.append[frame.append.length - 1].key
      : (frame.upserts === undefined || validItems(frame.upserts)) &&
        (frame.removals === undefined || Array.isArray(frame.removals) &&
         frame.removals.length <= MAX_ITEMS && frame.removals.every((key) => typeof key === 'string'));
    if (!valid) {
      retrySubscription(entry, 'invalid_patch');
      return;
    }
    sub.head.revision = frame.revision;
    if (!sub.bootstrapped) {
      sub.bytes += bytes;
      if (sub.bytes > MAX_BUFFER_BYTES || sub.buffer.length >= MAX_BUFFER_FRAMES) {
        retrySubscription(entry, 'bootstrap_overflow');
      } else {
        sub.buffer.push(frame);
      }
      return;
    }
    const changed = frame.revision > entry.revision;
    if (!apply(entry, frame)) {
      retrySubscription(entry, 'patch_gap');
      return;
    }
    if (sub.replayTarget !== null && entry.revision >= sub.replayTarget) {
      sub.replayTarget = null;
      present(entry, 'ready');
    } else if (changed) {
      present(entry, sub.replayTarget !== null || entry.view.error ? 'stale' : 'ready', entry.view.error);
    }
    acknowledge(entry);
  }

  function heartbeat(frame) {
    if (!Array.isArray(frame.heads) || frame.heads.length > MAX_ACTIVE) return;
    socket.deadline = now() + socket.hello.heartbeat * 3;
    const heads = new Map(frame.heads.map((head) => [head?.id, head]));
    for (const [id, entry] of subscriptions) {
      const delivered = entry.sub.head;
      if (!delivered) continue;
      const head = heads.get(id);
      if (!head || head.epoch !== delivered.epoch || head.revision !== delivered.revision) {
        retrySubscription(entry, 'heartbeat_gap');
      }
    }
  }

  function onMessage(id, frame, bytes = JSON.stringify(frame)?.length ?? 0) {
    if (socket?.id !== id) return;
    if (frame?.type === 'hello') {
      const live = frame.live?.version === 1 && typeof frame.live.session === 'string' &&
        Number.isFinite(frame.live.heartbeat_ms) && frame.live.heartbeat_ms >= 100 &&
        frame.live.heartbeat_ms <= 30_000 && frame.live.streams;
      const streams = Object.create(null);
      if (live) {
        for (const [name, kind] of Object.entries(frame.live.streams)) {
          if (kind === 'latest' || kind === 'append') streams[name] = kind;
        }
      }
      if (live && session && session !== frame.live.session) {
        for (const entry of entries.values()) discardData(entry);
      }
      if (live) session = frame.live.session;
      socket.hello = { live: !!live, streams, session: live ? session : undefined,
        heartbeat: live ? frame.live.heartbeat_ms : NEVER };
      socket.deadline = now() + socket.hello.heartbeat * 3;
      for (const entry of entries.values()) {
        if (!entry.listeners.size) continue;
        if (entry.dataSession && live && entry.dataSession !== session) discardData(entry);
        activate(entry);
      }
    } else if (socket.hello?.live && typeof frame?.type === 'string' && frame.type.startsWith('live_')) {
      if (bytes > MAX_FRAME_BYTES) {
        stall();
        return;
      }
      const entry = subscriptions.get(frame.id);
      if (frame.type === 'live_heartbeat') heartbeat(frame);
      else if (entry && frame.type === 'live_ready') ready(entry, frame);
      else if (entry && frame.type === 'live_patch') patch(entry, frame, bytes);
      else if (entry && frame.type === 'live_reset') retrySubscription(entry, frame.reason);
      else if (entry && frame.type === 'live_error') {
        cancel(entry);
        unsubscribe(entry);
        failure(entry, frame.reason, frame.status);
      }
    } else if (socket.hello) {
      for (const entry of entries.values()) {
        if (entry.listeners.size && entry.mode === 'legacy') legacyEvent(entry, frame);
      }
    }
    schedule();
  }

  function disconnect(id, reset = false) {
    if (!socket || socket.id !== id) return;
    socket = null;
    for (const entry of entries.values()) {
      if (!entry.listeners.size) continue;
      cancel(entry);
      unsubscribe(entry);
      stale(entry);
      entry.retryAt = NEVER;
      if (reset) entry.replay = false;
      entry.provisionalAt = now() + READY_MS;
    }
    schedule();
  }

  function stall() {
    if (!socket) return;
    const current = socket;
    disconnect(current.id);
    current.close();
  }

  function connect(id, sendFrame, close) {
    if (socket) disconnect(socket.id);
    // Fences requests started while there was no socket.
    for (const entry of entries.values()) {
      if (entry.task) cancel(entry);
      if (entry.listeners.size) entry.provisionalAt = now() + READY_MS;
    }
    socket = { id, send: sendFrame, close, hello: null, deadline: now() + HELLO_MS };
    schedule();
  }

  function refresh(desc) {
    const entry = entries.get(desc?.key);
    if (!entry?.listeners.size) return Promise.resolve();
    if (entry.task) return entry.task.promise;
    if (entry.provisionalAt < NEVER || (entry.sub && !entry.sub.head && entry.sub.deadline < NEVER)) {
      return Promise.resolve();
    }
    if (entry.mode === 'live' && socket?.hello?.live && !entry.sub) {
      startSubscription(entry);
      schedule();
      return Promise.resolve();
    }
    return load(entry, { provisional: !socket?.hello || (entry.mode === 'live' && !entry.sub?.head) });
  }

  function tick() {
    timer = undefined;
    timerAt = NEVER;
    const time = now();
    if (socket && time >= socket.deadline) stall();
    const visible = isVisible();
    for (const [key, entry] of entries) {
      if (!entry.listeners.size) {
        if (time >= entry.expires) entries.delete(key);
        continue;
      }
      if (entry.task && time >= entry.task.deadline) {
        cancel(entry);
        failure(entry, 'request_timeout');
      }
      if (entry.sub && time >= entry.sub.deadline) {
        entry.sub.deadline = NEVER;
        load(entry, { provisional: true });
        entry.retryAt = now() + READY_MS;
      }
      if (time >= entry.provisionalAt) {
        entry.provisionalAt = NEVER;
        load(entry, { provisional: true });
      }
      if (time >= entry.retryAt) {
        entry.retryAt = NEVER;
        if (entry.mode === 'live' && socket?.hello && !entry.sub?.head) {
          cancel(entry);
          unsubscribe(entry);
          startSubscription(entry);
        } else {
          load(entry, { provisional: !socket?.hello });
        }
      }
      if (visible && time >= entry.safetyAt) refresh(entry);
    }
    schedule();
  }

  function schedule() {
    let due = NEVER;
    if (running) {
      due = socket?.deadline ?? NEVER;
      const visible = isVisible();
      for (const entry of entries.values()) {
        if (!entry.listeners.size) {
          due = Math.min(due, entry.expires);
        } else {
          due = Math.min(due, entry.retryAt, entry.provisionalAt, entry.task?.deadline ?? NEVER,
            entry.sub?.deadline ?? NEVER, visible ? entry.safetyAt : NEVER);
        }
      }
    }
    // A row burst must not continuously cancel the already-armed deadline.
    if (due === timerAt) return;
    if (timer !== undefined) clearTimer(timer);
    timerAt = due;
    timer = due < NEVER ? setTimer(tick, Math.max(0, due - now())) : undefined;
  }

  function subscribe(desc, listener) {
    let entry = entries.get(desc.key);
    if (!entry?.listeners.size) {
      const active = [...entries.values()].filter((item) => item.listeners.size).length;
      if (active >= MAX_ACTIVE) {
        listener();
        return () => {};
      }
      if (!entry) {
        entry = {
          ...desc, listeners: new Set(), view: initialLiveState, rows: new Map(), rowBytes: 0, cursor: '',
          baseline: 0, baselineCursor: '', epoch: null, revision: null, etag: null,
          mode: 'pending', generation: 0, replay: true,
        };
        entries.set(desc.key, entry);
      }
      entry.listeners.add(listener);
      activate(entry);
      schedule();
    } else {
      entry.listeners.add(listener);
    }
    return () => {
      entry.listeners.delete(listener);
      if (entry.listeners.size) return;
      cancel(entry);
      unsubscribe(entry);
      if (entry.view.data !== undefined) stale(entry);
      entry.expires = now() + CACHE_MS;
      const inactive = [...entries.values()].filter((item) => !item.listeners.size);
      inactive.sort((a, b) => b.expires - a.expires);
      let bytes = 0;
      for (const [index, item] of inactive.entries()) {
        bytes += item.rowBytes;
        if (index >= MAX_CACHED || bytes > MAX_STATE_BYTES) entries.delete(item.key);
      }
      schedule();
    };
  }

  return {
    subscribe, refresh, connect, disconnect, onMessage,
    resolveHistory(desc, baseline) {
      const entry = entries.get(desc?.key);
      if (!entry || !entry.adapter?.reconcilesHistory || !entry.historyLost) return;
      if (baseline !== undefined && entry.baseline !== baseline) return;
      // A post-410 re-fetch is still outstanding (skipAfter set until the
      // replacement baseline snapshot lands): resolving now would clear the
      // warning on a baseline that is already being torn down, flashing a false
      // "healthy" before the replacement establishes coverage. Hold it.
      if (entry.skipAfter) return;
      entry.historyLost = false;
      if (entry.view.status === 'stale' && entry.view.error === 'history_expired') {
        const healthy = entry.mode === 'live' && socket?.hello?.live &&
          entry.sub?.bootstrapped && entry.sub.replayTarget === null && entry.failures === 0;
        present(entry, healthy ? 'ready' : 'stale');
      } else {
        present(entry, entry.view.status, entry.view.error);
      }
    },
    getSnapshot(desc) {
      if (!desc) return unsupportedLiveState;
      const entry = entries.get(desc.key);
      if (entry) return entry.view;
      const active = [...entries.values()].filter((item) => item.listeners.size).length;
      return active >= MAX_ACTIVE ? capacityState : initialLiveState;
    },
    start() {
      running = true;
      schedule();
    },
    stop() {
      running = false;
      if (socket) disconnect(socket.id);
      schedule();
    },
    visibilityChanged() {
      if (isVisible()) {
        if (socket && now() >= socket.deadline) stall();
        for (const entry of entries.values()) {
          if (entry.listeners.size && entry.view.status === 'stale') refresh(entry);
        }
      }
      schedule();
    },
  };
}
