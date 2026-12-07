import { liveAdapters } from './liveWire.js';

export const DEFAULT_WATCHDOG_EVENT_LIMIT = 100;

function subMsNanos(iso) {
  if (typeof iso !== 'string') return 0;
  const match = /\.(\d+)/.exec(iso);
  if (!match) return 0;
  return Number(match[1].padEnd(9, '0').slice(3, 9)) || 0;
}

export function compareWatchdogEventsDesc(a, b) {
  const ta = Date.parse(a?.time);
  const tb = Date.parse(b?.time);
  const validA = Number.isFinite(ta);
  const validB = Number.isFinite(tb);
  if (validA !== validB) return validB ? 1 : -1;
  if (validA && tb !== ta) return tb - ta;
  if (validA) {
    const na = subMsNanos(a.time);
    const nb = subMsNanos(b.time);
    if (nb !== na) return nb - na;
  }
  return 0;
}

export function formatWatchdogEditorYaml(doc) {
  if (!doc) return '';
  return doc.has_profile
    ? String(doc.yaml || '').replace(/^version:\s*\d+/m, `version: ${(doc.version || 0) + 1}`)
    : String(doc.yaml || '');
}

export function isNoBackendError(err) {
  if (!err) return false;
  const s = String(err);
  return (
    s === 'source_unavailable' ||
    s === 'HTTP 503' ||
    s.includes('no backend configured') ||
    s.includes('not configured on this server')
  );
}

export function isMachineNotFoundError(err) {
  return err === 'unknown machine';
}

Object.assign(liveAdapters, {
  'watchdog.hosts': {
    present(rows, meta) {
      const hosts = Array.from(rows.values());
      hosts.sort((a, b) => (a.machine < b.machine ? -1 : Number(a.machine > b.machine)));
      return {
        summary: meta?.summary ?? null,
        policy: meta?.policy ?? {},
        hosts,
        legacy: !!meta?.legacy,
      };
    },
    legacy: {
      url: () => '/api/watchdog',
      snapshot(data) {
        if (!data || !Array.isArray(data.hosts)) return null;
        const rows = new Map();
        for (const h of data.hosts) {
          if (typeof h?.machine === 'string' && h.machine) rows.set(h.machine, h);
        }
        return {
          rows,
          meta: { summary: data.summary || null, policy: data.policy || {}, legacy: true },
        };
      },
      event: () => null,
    },
  },
  'watchdog.events': {
    present(rows, meta) {
      const events = Array.from(rows, ([key, ev]) => (
        ev && typeof ev === 'object' ? { ...ev, _liveKey: key } : ev
      ));
      if (!meta?.legacy) {
        events.sort(compareWatchdogEventsDesc);
      }
      return {
        events: events.slice(0, DEFAULT_WATCHDOG_EVENT_LIMIT),
        legacy: !!meta?.legacy,
      };
    },
    legacy: {
      url: () => '/api/watchdog/events',
      snapshot(data) {
        if (!data || !Array.isArray(data.events)) return null;
        const rows = new Map();
        data.events.forEach((ev, idx) => {
          const key = ev?.id || `${ev?.machine || ''}-${ev?.time || ''}-${ev?.kind || ''}-${idx}`;
          rows.set(key, ev);
        });
        return { rows, meta: { legacy: true } };
      },
      event: () => null,
    },
  },
  'watchdog.policy': {
    present(rows, meta) {
      const doc = rows.get('policy') ?? null;
      if (!doc) return null;
      return { ...doc, legacy: !!meta?.legacy };
    },
    legacy: {
      url: () => '/api/watchdog/policy',
      snapshot(data) {
        if (!data || typeof data.has_profile !== 'boolean') return null;
        return { rows: new Map([['policy', data]]), meta: { legacy: true } };
      },
      event: () => null,
    },
  },
  'watchdog.machine': {
    normalize(params) {
      const id = typeof params?.scope === 'string' ? params.scope.trim() : '';
      return id || null;
    },
    present(rows, meta) {
      const present = meta?.present !== false;
      const machine = present ? (rows.get('machine') ?? null) : null;
      const watchdog = present ? (rows.get('watchdog') ?? null) : null;
      return {
        machine,
        watchdog,
        server_version: meta?.server_version ?? '',
        present,
        legacy: !!meta?.legacy,
      };
    },
    legacy: {
      url: (scope) => `/api/machines/${encodeURIComponent(scope)}`,
      snapshot(data) {
        if (!data?.machine?.id) return null;
        const rows = new Map([['machine', data.machine]]);
        if (data.watchdog) rows.set('watchdog', data.watchdog);
        return {
          rows,
          meta: {
            server_version: data.server_version || '',
            present: true,
            legacy: true,
          },
        };
      },
      event(frame, scope) {
        if (frame?.type === 'machine' && frame.machine?.id === scope) {
          return { key: 'machine', value: frame.machine };
        }
        if (frame?.type === 'machine_removed' && frame.on === scope) {
          return { key: 'machine' };
        }
        return null;
      },
    },
  },
});
