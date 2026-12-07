import { describeLiveKey, liveAdapters } from './liveWire.js';

function subMsNanos(iso) {
  if (typeof iso !== 'string') return 0;
  const match = /\.(\d+)/.exec(iso);
  if (!match) return 0;
  return Number(match[1].padEnd(9, '0').slice(3, 9)) || 0;
}

function compareTimeAsc(aIso, bIso) {
  const ta = Date.parse(aIso);
  const tb = Date.parse(bIso);
  const validA = Number.isFinite(ta);
  const validB = Number.isFinite(tb);
  if (validA !== validB) return validA ? -1 : 1;
  if (validA && ta !== tb) return ta - tb;
  if (validA) return subMsNanos(aIso) - subMsNanos(bIso);
  return 0;
}

export function compareEvidenceSessions(a, b) {
  const timeCmp = compareTimeAsc(b?.started, a?.started);
  if (timeCmp !== 0) return timeCmp;
  const sa = String(a?.session ?? '');
  const sb = String(b?.session ?? '');
  if (sa !== sb) return sa < sb ? -1 : 1;
  const ma = String(a?.machine ?? '');
  const mb = String(b?.machine ?? '');
  return ma < mb ? -1 : Number(ma > mb);
}

export function compareManifestSegments(a, b) {
  const timeCmp = compareTimeAsc(a?.start, b?.start);
  if (timeCmp !== 0) return timeCmp;
  const fa = String(a?.file ?? '');
  const fb = String(b?.file ?? '');
  return fa < fb ? -1 : Number(fa > fb);
}

export function normalizeEvidenceSessionsParams(params) {
  if (!params || typeof params !== 'object') return '';
  if (typeof params.scope === 'string' && !('q' in params) && !('machine' in params) && !('kind' in params)) {
    const raw = new URLSearchParams(params.scope);
    const out = new URLSearchParams();
    const kind = raw.get('kind') || '';
    const machine = raw.get('machine') || '';
    const q = (raw.get('q') || '').trim().toLowerCase();
    if (kind) out.set('kind', kind);
    if (machine) out.set('machine', machine);
    if (q) out.set('q', q);
    return out.toString();
  }
  const kind = typeof params.kind === 'string' ? params.kind : '';
  const machine = typeof params.machine === 'string' ? params.machine : '';
  const q = typeof params.q === 'string' ? params.q.trim().toLowerCase() : '';
  const qs = new URLSearchParams();
  if (kind) qs.set('kind', kind);
  if (machine) qs.set('machine', machine);
  if (q) qs.set('q', q);
  return qs.toString();
}

export function normalizeEvidenceManifestParams(params) {
  if (!params || typeof params !== 'object') return null;
  const raw = typeof params.machine === 'string'
    ? params.machine
    : typeof params.scope === 'string'
      ? params.scope
      : '';
  const machine = raw.trim();
  if (!machine || machine === '.' || machine === '..' || /[/\\\0]/.test(machine)) return null;
  return machine;
}

export function isEvidenceNoBackendError(err) {
  if (!err) return false;
  const s = String(err);
  return (
    s === 'source_unavailable' ||
    s === 'HTTP 503' ||
    s.includes('no backend configured') ||
    s.includes('not configured')
  );
}

export function registerEvidenceAdapters(adapters = liveAdapters) {
  if (!adapters['evidence.sync']) {
    adapters['evidence.sync'] = {
      normalize(params) {
        return params && Object.keys(params).length ? null : '';
      },
      present(rows, meta) {
        const workers = Array.from(rows.values());
        workers.sort((a, b) => (a.machine < b.machine ? -1 : Number(a.machine > b.machine)));
        return {
          workers,
          disk: meta?.disk ?? null,
          ...(meta?.legacy ? { legacy: true } : {}),
        };
      },
      legacy: {
        url: () => '/api/evidence/sync',
        snapshot(data) {
          if (!data || !Array.isArray(data.workers)) return null;
          const rows = new Map();
          for (const w of data.workers) {
            if (typeof w?.machine === 'string' && w.machine) rows.set(w.machine, w);
          }
          return {
            rows,
            meta: { disk: data.disk ?? null, legacy: true },
          };
        },
        event: () => null,
      },
    };
  }

  if (!adapters['evidence.sessions']) {
    adapters['evidence.sessions'] = {
      normalize: normalizeEvidenceSessionsParams,
      present(rows, meta) {
        const sessions = Array.from(rows.values());
        sessions.sort(compareEvidenceSessions);
        return {
          sessions,
          ...(meta?.legacy ? { legacy: true } : {}),
        };
      },
      legacy: {
        url: (scope) => (scope ? `/api/evidence/sessions?${scope}` : '/api/evidence/sessions'),
        snapshot(data) {
          if (!data || !Array.isArray(data.sessions)) return null;
          const rows = new Map();
          for (const s of data.sessions) {
            if (typeof s?.machine === 'string' && s.machine && typeof s?.session === 'string' && s.session) {
              rows.set(`${s.machine}/${s.session}`, s);
            }
          }
          return {
            rows,
            meta: { legacy: true },
          };
        },
        event: () => null,
      },
    };
  }

  if (!adapters['evidence.manifest']) {
    adapters['evidence.manifest'] = {
      normalize: normalizeEvidenceManifestParams,
      present(rows, meta) {
        const segments = Array.from(rows.values());
        segments.sort(compareManifestSegments);
        return {
          segments,
          ...(meta?.legacy ? { legacy: true } : {}),
        };
      },
      legacy: {
        url: (scope) => `/api/evidence/manifest/${encodeURIComponent(scope)}`,
        snapshot(data) {
          if (!data || !Array.isArray(data.segments)) return null;
          const rows = new Map();
          for (const sg of data.segments) {
            if (typeof sg?.file === 'string' && sg.file) rows.set(sg.file, sg);
          }
          return {
            rows,
            meta: { legacy: true },
          };
        },
        event: () => null,
      },
    };
  }
}

registerEvidenceAdapters();

export function syncSignature(sync) {
  if (!sync || typeof sync !== 'object') return '';
  return JSON.stringify([
    sync.state || '',
    sync.trigger || '',
    sync.started || '',
    sync.finished || '',
    sync.segments || 0,
    sync.fetched || 0,
    sync.resumed || 0,
    sync.rejected || 0,
    sync.skipped || 0,
    sync.bytes || 0,
    sync.error || '',
  ]);
}

/**
 * Shared reconciliation path for Sync-tab activation and post-pull feedback.
 * Skips redundant HTTP GETs when live push has already delivered a ready,
 * matching view; retries once if an older in-flight GET resolved beforehand.
 */
export async function reconcileEvidenceTopic(store, stream, params, refreshFn, isApplied, adapters = liveAdapters) {
  const desc = describeLiveKey(stream, params, adapters);
  const readCurrent = () => (store && desc ? store.getSnapshot(desc) : undefined);
  const defaultReady = (view) => Boolean(view && view.status === 'ready' && !view.data?.legacy);
  const check = (view) => (isApplied ? isApplied(view?.data, view) : defaultReady(view));

  if (store && desc && check(readCurrent())) {
    return;
  }
  await refreshFn();
  if (isApplied && store && desc && !check(readCurrent())) {
    await refreshFn();
  }
}
