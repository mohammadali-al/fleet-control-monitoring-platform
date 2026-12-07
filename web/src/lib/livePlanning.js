import { MAX_ITEMS, describeLiveKey, liveAdapters } from './liveWire.js';

const isKey = (key) => typeof key === 'string' && key.length > 0 && key.length <= 160;
const normalizeSingleton = (params) => (params && Object.keys(params).length ? null : '');

function compareByNameThenID(a, b) {
  const la = String(a?.name || '').toLowerCase();
  const lb = String(b?.name || '').toLowerCase();
  if (la !== lb) return la < lb ? -1 : 1;
  const na = String(a?.name || '');
  const nb = String(b?.name || '');
  if (na !== nb) return na < nb ? -1 : 1;
  const ia = String(a?.id || '');
  const ib = String(b?.id || '');
  return ia < ib ? -1 : Number(ia > ib);
}

function compareTests(a, b) {
  const ta = Date.parse(a?.created_at) || 0;
  const tb = Date.parse(b?.created_at) || 0;
  if (ta !== tb) return ta - tb;
  const ia = String(a?.id || '');
  const ib = String(b?.id || '');
  return ia < ib ? -1 : Number(ia > ib);
}

function compareRuns(orderIndex) {
  return (a, b) => {
    const ta = Date.parse(a?.created_at) || 0;
    const tb = Date.parse(b?.created_at) || 0;
    if (tb !== ta) return tb - ta;
    const ia = orderIndex.has(a?.run_id) ? orderIndex.get(a.run_id) : -1;
    const ib = orderIndex.has(b?.run_id) ? orderIndex.get(b.run_id) : -1;
    if (ia !== ib) return ia - ib;
    const ra = String(a?.run_id || '');
    const rb = String(b?.run_id || '');
    return ra < rb ? -1 : Number(ra > rb);
  };
}

export function registerPlanningAdapters(adapters = liveAdapters) {
  if (!adapters.projects) {
    adapters.projects = {
      normalize: normalizeSingleton,
      present(rows, meta) {
        const testsByProject = new Map();
        const projects = [];
        for (const [key, value] of rows) {
          if (key.startsWith('t:')) {
            if (!value?.project_id) continue;
            let list = testsByProject.get(value.project_id);
            if (!list) {
              list = [];
              testsByProject.set(value.project_id, list);
            }
            list.push(value);
          } else if (key.startsWith('p:')) {
            projects.push(value);
          }
        }
        const assembled = projects.map((proj) => {
          const tests = (testsByProject.get(proj.id) || []).slice().sort(compareTests);
          return { ...proj, tests };
        });
        assembled.sort(compareByNameThenID);
        return {
          projects: assembled,
          active: meta?.active ?? null,
          ...(meta?.legacy ? { legacy: true } : {}),
        };
      },
      legacy: {
        url: () => '/api/projects',
        snapshot(data) {
          if (!Array.isArray(data?.projects)) return null;
          const rows = new Map();
          for (const proj of data.projects) {
            if (!isKey(proj?.id) || !Array.isArray(proj.tests)) return null;
            const { tests, ...summary } = proj;
            rows.set(`p:${proj.id}`, summary);
            for (const test of tests) {
              if (!isKey(test?.id)) return null;
              rows.set(`t:${proj.id}:${test.id}`, test);
            }
          }
          if (rows.size > MAX_ITEMS) return null;
          return { rows, meta: { active: data.active ?? null, legacy: true } };
        },
        event: () => null,
      },
    };
  }

  if (!adapters['maneuver.definitions']) {
    adapters['maneuver.definitions'] = {
      normalize: normalizeSingleton,
      present(rows, meta) {
        const maneuvers = Array.from(rows.values()).sort(compareByNameThenID);
        return {
          maneuvers,
          ...(meta?.legacy ? { legacy: true } : {}),
        };
      },
      legacy: {
        url: () => '/api/maneuvers',
        snapshot(data) {
          if (!Array.isArray(data?.maneuvers) || data.maneuvers.length > MAX_ITEMS ||
              data.maneuvers.some((m) => !isKey(m?.id))) {
            return null;
          }
          return {
            rows: new Map(data.maneuvers.map((m) => [m.id, m])),
            meta: { legacy: true },
          };
        },
        event: () => null,
      },
    };
  }

  if (!adapters['maneuver.runs']) {
    adapters['maneuver.runs'] = {
      normalize: normalizeSingleton,
      present(rows, meta) {
        const order = Array.isArray(meta?.order) ? meta.order : [];
        const orderIndex = new Map(order.map((id, idx) => [id, idx]));
        const runs = Array.from(rows.values()).sort(compareRuns(orderIndex));
        return {
          runs,
          ...(meta?.legacy ? { legacy: true } : {}),
        };
      },
      legacy: {
        url: () => '/api/maneuvers/runs',
        snapshot(data) {
          if (!Array.isArray(data?.runs) || data.runs.length > MAX_ITEMS ||
              data.runs.some((r) => !isKey(r?.run_id))) {
            return null;
          }
          return {
            rows: new Map(data.runs.map((r) => [r.run_id, r])),
            meta: { order: data.runs.map((r) => r.run_id), legacy: true },
          };
        },
        event(frame) {
          if (frame?.type === 'maneuver' && isKey(frame.maneuver?.run_id)) {
            return { key: frame.maneuver.run_id, value: frame.maneuver };
          }
          return null;
        },
      },
    };
  }

  if (!adapters['baseline.items']) {
    adapters['baseline.items'] = {
      normalize: normalizeSingleton,
      present(rows, meta) {
        const items = Array.from(rows.values()).sort(compareByNameThenID);
        return {
          items,
          ...(meta?.legacy ? { legacy: true } : {}),
        };
      },
      legacy: {
        url: () => '/api/baseline',
        snapshot(data) {
          if (!Array.isArray(data?.items) || data.items.length > MAX_ITEMS ||
              data.items.some((it) => !isKey(it?.id))) {
            return null;
          }
          return {
            rows: new Map(data.items.map((it) => [it.id, it])),
            meta: { legacy: true },
          };
        },
        event: () => null,
      },
    };
  }

  if (!adapters['monitor.config']) {
    adapters['monitor.config'] = {
      present(rows, meta) {
        return rows.get('config') ?? meta;
      },
      legacy: {
        url: () => '/api/monitor/config',
        snapshot(data) {
          return data?.settings && { rows: new Map(), meta: { ...data, legacy: true } };
        },
        event: () => null,
      },
    };
  }
}

registerPlanningAdapters();

const isNoBackendError = (err) => (
  typeof err === 'string' && (err.includes('not configured') || err === 'source_unavailable')
);

export function deriveViewStatus(view, fallbackLabel) {
  const hasData = view.data !== undefined;
  const noBackend = !hasData && view.status === 'unavailable' && isNoBackendError(view.error);
  const loading = !hasData && view.status === 'loading';
  let error = '';
  if (!noBackend && view.status === 'unavailable') {
    error = view.error || `Could not load ${fallbackLabel}`;
  } else if (!noBackend && view.status === 'stale' && view.error && view.error !== 'events_unavailable') {
    error = view.error;
  }
  return { noBackend, loading, error };
}

/**
 * Reconciles a single live-state topic after a mutation. If a push already
 * delivered the committed state, avoids redundant GETs; if an older in-flight
 * refresh resolved before the mutation took effect, retries once to fence it.
 */
export async function reconcileTopic(store, stream, refreshFn, isApplied) {
  const desc = describeLiveKey(stream, undefined);
  const readCurrent = () => (store && desc ? store.getSnapshot(desc).data : undefined);
  if (isApplied && store && desc && isApplied(readCurrent())) {
    return;
  }
  await refreshFn();
  if (isApplied && store && desc && !isApplied(readCurrent())) {
    await refreshFn();
  }
}
