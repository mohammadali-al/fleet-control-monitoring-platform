import { describeLiveKey, liveAdapters } from './liveWire.js';

export const ENROLL_SCOPE_HEADER = 'X-Live-Scope';
const isKey = (key) => typeof key === 'string' && key.length > 0 && key.length <= 160;
const normalizeSingleton = (params) => (params && Object.keys(params).length ? null : '');

export function registerEnrollAdapters(adapters = liveAdapters) {
  if (!adapters['enroll.machines']) {
    adapters['enroll.machines'] = {
      normalize: normalizeSingleton,
      present(rows, meta) {
        const machines = Array.from(rows.values());
        machines.sort((a, b) => (a.id < b.id ? -1 : Number(a.id > b.id)));
        return {
          enabled: Boolean(meta?.enabled),
          machines,
          ...(meta?.legacy ? { legacy: true } : {}),
        };
      },
      legacy: {
        url: () => '/api/enroll/machines',
        snapshot(data) {
          if (!Array.isArray(data?.machines) || data.machines.length > MAX_ITEMS_LIMIT ||
              data.machines.some((row) => !isKey(row?.id))) {
            return null;
          }
          return {
            rows: new Map(data.machines.map((row) => [row.id, row])),
            meta: { enabled: true, legacy: true },
          };
        },
        event(frame) {
          if (frame?.type === 'machine_removed' && isKey(frame.on)) {
            return { key: frame.on };
          }
          if (frame?.type === 'machine' && frame.machine?.enrolled_via === 'token' &&
              frame.machine.removed && isKey(frame.machine.id)) {
            return { key: frame.machine.id };
          }
          return null;
        },
      },
    };
  }

  if (!adapters['enroll.token']) {
    adapters['enroll.token'] = {
      scopeHeader: ENROLL_SCOPE_HEADER,
      normalize(params) {
        const handle = typeof params?.scope === 'string'
          ? params.scope
          : typeof params?.handle === 'string'
            ? params.handle
            : '';
        return /^[a-zA-Z0-9_-]{1,160}$/.test(handle) ? handle : null;
      },
      present(rows) {
        const status = rows.get('status') ?? null;
        if (!status || typeof status.state !== 'string') return null;
        return {
          state: status.state,
          machine_id: status.machine_id || '',
        };
      },
    };
  }
}

const MAX_ITEMS_LIMIT = 8192;

registerEnrollAdapters();

/**
 * Common recovery path after a mutation without subscribing twice.
 * Skips redundant HTTP GETs when live push already landed the expected state.
 */
export async function reconcileLiveTopic(store, stream, params, refreshFn, isApplied, adapters = liveAdapters) {
  const desc = describeLiveKey(stream, params, adapters);
  const readCurrent = () => (store && desc ? store.getSnapshot(desc) : undefined);
  const check = (view) => {
    if (!view || view.status !== 'ready' || view.data === undefined) return false;
    return isApplied ? isApplied(view.data, view) : !view.data.legacy;
  };
  if (store && desc && check(readCurrent())) {
    return;
  }
  await refreshFn();
  if (isApplied && store && desc && !check(readCurrent())) {
    await refreshFn();
  }
}
