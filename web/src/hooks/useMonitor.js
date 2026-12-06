import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { api } from '../lib/api';
import { useLiveState } from '../lib/liveState';
import { liveAdapters, readLiveSnapshot, requestLive } from '../lib/liveWire';
import { mergeMonitorArrivals, mergeTailSnapshot, serverNowFrom } from '../lib/monitorChart';

const RETENTION_MS = 600_000;
const LEGACY_TAIL_SEC = 70;
const emptyOverlay = { commands: [], intervals: [] };

Object.assign(liveAdapters, {
  'monitor.samples': {
    present(rows) {
      return Array.from(rows);
    },
  },
  'monitor.config': {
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
  },
  'monitor.overlays': {
    present(rows) {
      const commands = [];
      const bins = [];
      for (const [key, value] of rows) {
        if (key.startsWith('cmd:')) commands.push(value);
        else if (key.startsWith('bin:')) bins.push(value);
      }
      bins.sort((a, b) => Date.parse(a.start) - Date.parse(b.start));
      return {
        commands: commands.map((cmd) => ({
          ...commandView(cmd),
          interval_packets: bins.map((bin) => bin.sessions?.[cmd.session] ?? null),
        })).sort((a, b) => a.startMs - b.startMs),
        intervals: bins.map(intervalView),
      };
    },
  },
  // One legacy composite fetch serves whichever topics the server omitted.
  'monitor.legacy': {
    present: (_, meta) => meta,
    legacy: {
      url: () => `/api/monitor/live?window=${LEGACY_TAIL_SEC}`,
      snapshot(data) {
        return data?.now && { rows: new Map(), meta: data };
      },
      event: () => null,
    },
  },
});

function commandView(c) {
  return {
    ...c, shot: c.shot || '', startMs: Date.parse(c.start), endMs: c.end ? Date.parse(c.end) : null,
    interval_packets: c.interval_packets ?? null,
  };
}

function intervalView(bin) {
  return {
    startMs: Date.parse(bin.start), endMs: Date.parse(bin.end),
    packets: bin.packets ?? 0, packetsKnown: bin.packets_known !== false,
  };
}

function legacyOverlay(data) {
  return {
    snapNowMs: Date.parse(data.now), windowSec: data.window_sec,
    commands: (data.commands || []).map(commandView), intervals: (data.intervals || []).map(intervalView),
  };
}

function legacyPoints(data) {
  return (data.series || []).flatMap(({ points, ...series }) => points.map((point) => ({ ...series, ...point })));
}

function configSummary(config) {
  const targets = {};
  const jobs = (config?.jobs || []).map((j) => {
    const types = new Set();
    for (const { target } of j.targets || []) {
      types.add(target.type);
      targets[target.id] = `${target.type} ${target.address}`;
    }
    const label = j.origin || (j.dns_name && `dns://${j.dns_name}`) || j.ip;
    return {
      id: j.id, key: j.history_key, label: `${label} · ${j.ip}`, ip: j.ip,
      origin: j.origin, agents: j.agents || [], probe_types: Array.from(types),
    };
  });
  return { jobs, job: jobs.find((j) => j.id === config?.active_job_id) ?? jobs[0] ?? null, targets,
    agents: config?.agents || [] };
}

function useLegacyMonitorSocket(enabled, addPoints) {
  useEffect(() => {
    if (!enabled) return;
    let active = true;
    let attempt = 0;
    let timer;
    let socket;
    function connect() {
      const url = new URL('/ws/monitor', window.location.href);
      url.protocol = url.protocol === 'https:' ? 'wss:' : 'ws:';
      socket = new WebSocket(url);
      socket.onopen = () => { attempt = 0; };
      socket.onmessage = ({ data }) => {
        if (!active) return;
        try {
          const message = JSON.parse(data);
          if (message.type === 'samples' && Array.isArray(message.points)) addPoints(message.points);
        } catch {
          // A malformed legacy frame is repaired by the shared safety read.
        }
      };
      socket.onclose = () => {
        if (active) timer = window.setTimeout(connect, Math.min(10_000, 500 * ++attempt));
      };
    }
    connect();
    return () => {
      active = false;
      window.clearTimeout(timer);
      socket?.close();
    };
  }, [enabled, addPoints]);
}

export function useMonitor({ live = true } = {}) {
  const [paused, setPaused] = useState(false);
  const [renderTick, setRenderTick] = useState(0);
  const [historyGap, setHistoryGap] = useState(false);
  const [oldOverlay, setOldOverlay] = useState(emptyOverlay);
  const seriesMapRef = useRef({});
  const clock = useRef(null);
  const pieces = useRef(new Set());
  const backfill = useRef(null);
  const filled = useRef(false);
  const gapChecked = useRef(false);
  const legacyView = useRef(null);

  const samples = useLiveState('monitor.samples', undefined, { enabled: live });
  const overlays = useLiveState('monitor.overlays', undefined, { enabled: live });
  const configView = useLiveState('monitor.config');
  const legacySamples = live && samples.error === 'unsupported_stream';
  const legacyOverlays = live && overlays.error === 'unsupported_stream';
  const legacy = useLiveState('monitor.legacy', undefined, { enabled: legacySamples || legacyOverlays });
  const sampleState = legacySamples ? legacy : samples;
  const overlayState = legacyOverlays ? legacy : overlays;
  const config = configView.data ?? null;

  const serverNow = useCallback(() => (
    clock.current ? serverNowFrom(clock.current, performance.now()) : Date.now()
  ), []);
  const anchorClock = useCallback((stamp) => {
    const t = Date.parse(stamp);
    if (!Number.isFinite(t) || (clock.current && t <= clock.current.lastStamp)) return;
    const received = performance.now();
    const current = clock.current ? serverNowFrom(clock.current, received) : t;
    clock.current = { lastStamp: t, serverNowMs: Math.max(t, current), recvClientMs: received };
  }, []);
  const addPoints = useCallback((points, backfilling = false) => {
    const cutoff = clock.current ? serverNow() - RETENTION_MS : -Infinity;
    seriesMapRef.current = mergeMonitorArrivals(seriesMapRef.current, points, cutoff, backfilling);
  }, [serverNow]);

  useEffect(() => {
    if (!live || !samples.data) return;
    const next = new Set();
    const arrivals = [];
    let incomplete = false;
    for (const [key, piece] of samples.data) {
      next.add(key);
      if (pieces.current.has(key)) continue;
      anchorClock(piece.now);
      arrivals.push(...(piece.points || []));
      incomplete ||= !!piece.incomplete;
    }
    const first = pieces.current.size === 0;
    pieces.current = next;
    addPoints(arrivals);
    if (incomplete) setHistoryGap(true);
    if (first) setRenderTick((t) => t + 1);
  }, [live, samples.data, anchorClock, addPoints]);

  useEffect(() => {
    if (!legacy.data) return;
    legacyView.current = legacy.data;
    const hadClock = !!clock.current;
    if (legacySamples) {
      anchorClock(legacy.data.now);
      addPoints(legacyPoints(legacy.data));
    }
    if (legacyOverlays) {
      const tail = legacyOverlay(legacy.data);
      setOldOverlay((previous) => mergeTailSnapshot(previous, tail, RETENTION_MS));
    }
    if (!hadClock) setRenderTick((t) => t + 1);
  }, [legacy.data, legacySamples, legacyOverlays, anchorClock, addPoints]);

  useLegacyMonitorSocket(legacySamples && legacy.data !== undefined, addPoints);

  useEffect(() => {
    if (!live) return;
    return () => {
      backfill.current?.abort();
      backfill.current = null;
    };
  }, [live]);

  // The range's cursor is fixed at the first paint. Pushes may continue while
  // its pages arrive. Shared live state owns reconnect and tail recovery.
  useEffect(() => {
    if (!live || backfill.current) return;
    const last = samples.data?.[samples.data.length - 1];
    const recovering = samples.error === 'history_expired' && last && !gapChecked.current &&
      filled.current && last[0] !== filled.current;
    if (filled.current && !recovering) return;
    if (!last && !legacy.data) return;
    if (last && samples.status !== 'ready' && !recovering) return;

    const controller = new AbortController();
    backfill.current = controller;
    const startLegacy = legacy.data;
    const useLegacy = !last || legacyOverlays && legacy.data;
    const timeout = window.setTimeout(() => controller.abort('timeout'), 20_000);
    async function readBand() {
      if (last) {
        const [cursor] = last;
        const reply = await readLiveSnapshot(requestLive, {
          stream: 'monitor.samples', kind: 'append', scope: `older:${cursor}`,
        }, { after: '', controller });
        if (controller.signal.aborted) return;
        if (!reply?.items || reply.cursor !== cursor) {
          setHistoryGap(true);
        } else {
          const older = [];
          for (const piece of reply.items.values()) {
            older.push(...(piece.points || []));
            if (piece.incomplete) setHistoryGap(true);
          }
          addPoints(older, true);
        }
      }
      if (useLegacy) {
        const reply = await api('GET', '/api/monitor/live?window=600', undefined, {
          signal: controller.signal, maxBytes: 16 * 1024 * 1024,
        });
        if (controller.signal.aborted) return;
        if (reply.ok) {
          const full = reply.data;
          if (legacySamples) {
            const boundary = Date.parse(startLegacy.now) - LEGACY_TAIL_SEC * 1000;
            addPoints(legacyPoints(full).filter((p) => Date.parse(p.t) < boundary), true);
          }
          if (legacyOverlays) {
            const tail = legacyView.current;
            const fullOverlay = legacyOverlay(full);
            setOldOverlay(tail && Date.parse(tail.now) > Date.parse(full.now)
              ? mergeTailSnapshot(fullOverlay, legacyOverlay(tail), RETENTION_MS)
              : fullOverlay);
          }
        } else if (legacySamples) {
          setHistoryGap(true);
        }
      }
    }
    readBand().catch(() => {
      if (!controller.signal.aborted) setHistoryGap(true);
    }).finally(() => {
      window.clearTimeout(timeout);
      if (backfill.current !== controller) return;
      backfill.current = null;
      if (controller.signal.aborted && controller.signal.reason !== 'timeout') return;
      if (controller.signal.aborted) setHistoryGap(true);
      filled.current = last?.[0] ?? 'legacy';
      if (recovering) gapChecked.current = true;
    });
  }, [live, samples.data, samples.status, samples.error, legacy.data, legacySamples, legacyOverlays, addPoints]);

  useEffect(() => {
    if (!live) return;
    const timer = window.setInterval(() => {
      if (!document.hidden) {
        addPoints([]);
        if (!paused) setRenderTick((t) => t + 1);
      }
    }, 1000);
    return () => window.clearInterval(timer);
  }, [live, paused, addPoints]);

  const togglePause = useCallback(() => setPaused((was) => !was), []);
  const writeConfig = useCallback(async (url, payload) => {
    const reply = await api('POST', url, payload);
    if (reply.ok && config?.legacy) await configView.refresh();
    return reply;
  }, [config?.legacy, configView.refresh]);
  const saveSettings = useCallback((payload) => writeConfig('/api/monitor/settings', payload), [writeConfig]);
  const createJob = useCallback((payload) => writeConfig('/api/monitor/jobs', payload), [writeConfig]);
  const updateJob = useCallback((id, payload) => writeConfig(`/api/monitor/jobs/${encodeURIComponent(id)}`, payload), [writeConfig]);
  const deleteJob = useCallback((id) => writeConfig(`/api/monitor/jobs/${encodeURIComponent(id)}/delete`, {}), [writeConfig]);
  const setTargetInterval = useCallback((id, target, interval_ms) => (
    writeConfig(`/api/monitor/jobs/${encodeURIComponent(id)}/interval`, { target, interval_ms })
  ), [writeConfig]);

  const summary = useMemo(() => configSummary(config), [config]);
  const overlay = legacyOverlays ? oldOverlay : overlays.data ?? emptyOverlay;
  const liveSnapshot = useMemo(() => ({ ...summary, ...overlay }), [summary, overlay]);
  const noBackendError = (error) => error?.includes('not configured');
  const noBackend = noBackendError(configView.error) || noBackendError(sampleState.error) ||
    !config && !sampleState.data && configView.error === 'source_unavailable' && sampleState.error === 'source_unavailable';
  const liveError = historyGap || sampleState.error === 'history_expired'
    ? 'Some older readings are unavailable. The chart retains the readings it recovered.'
    : sampleState.status === 'stale' || overlayState.status === 'stale'
      ? 'Live data is reconnecting. Showing the last received data.'
      : sampleState.status === 'unavailable' || overlayState.status === 'unavailable'
        ? 'Monitor live data is unavailable.'
        : '';

  return {
    paused, togglePause, noBackend, seriesMapRef, liveSnapshot, liveError, renderTick, serverNow,
    config, configLoaded: configView.status !== 'loading',
    configError: noBackend ? '' : configView.error || '',
    saveSettings, createJob, updateJob, deleteJob, setTargetInterval,
  };
}
