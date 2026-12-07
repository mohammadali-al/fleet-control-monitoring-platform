import { useCallback, useContext, useEffect, useMemo, useRef, useState } from 'react';
import { api } from '../lib/api';
import { LiveStateContext, useLiveState } from '../lib/liveState';
import { describeLiveKey, liveAdapters } from '../lib/liveWire';
import { mergeMonitorArrivals, mergeTailSnapshot, serverNowFrom } from '../lib/monitorChart';
import {
  RETENTION_MS,
  createMonitorLiveController,
  emptyOverlay,
  legacyOverlay,
  legacyPoints,
  registerMonitorAdapters,
} from '../lib/monitorLive';

registerMonitorAdapters(liveAdapters);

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
  return {
    jobs,
    job: jobs.find((j) => j.id === config?.active_job_id) ?? jobs[0] ?? null,
    targets,
    agents: config?.agents || [],
  };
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
  const legacyView = useRef(null);

  const store = useContext(LiveStateContext);
  const samplesDesc = useMemo(() => describeLiveKey('monitor.samples'), []);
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

  const callbacksRef = useRef({});
  callbacksRef.current = {
    resolveHistory: (baseline) => store?.resolveHistory?.(samplesDesc, baseline),
    serverNow,
    anchorClock,
    addPoints,
    onLegacyOverlay: (full) => {
      const tail = legacyView.current;
      const fullOverlay = legacyOverlay(full);
      setOldOverlay(tail && Date.parse(tail.now) > Date.parse(full.now)
        ? mergeTailSnapshot(fullOverlay, legacyOverlay(tail), RETENTION_MS)
        : fullOverlay);
    },
    onFirstPaint: () => setRenderTick((t) => t + 1),
    onGapChange: (gap) => setHistoryGap(gap),
  };

  const controllerRef = useRef(null);
  if (!controllerRef.current) {
    controllerRef.current = createMonitorLiveController({
      resolveHistory: (baseline) => callbacksRef.current.resolveHistory(baseline),
      serverNow: () => callbacksRef.current.serverNow(),
      anchorClock: (stamp) => callbacksRef.current.anchorClock(stamp),
      onPoints: (points, backfilling) => callbacksRef.current.addPoints(points, backfilling),
      onLegacyOverlay: (full) => callbacksRef.current.onLegacyOverlay(full),
      onFirstPaint: () => callbacksRef.current.onFirstPaint(),
      onGapChange: (gap) => callbacksRef.current.onGapChange(gap),
    });
  }

  useEffect(() => () => controllerRef.current?.destroy(), []);

  useEffect(() => {
    controllerRef.current?.setLive(live);
  }, [live]);

  useEffect(() => {
    controllerRef.current?.ingestSamples(samples, live);
  }, [live, samples.data, samples.status, samples.error]);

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
    controllerRef.current?.ingestLegacy({
      live,
      legacySamples,
      legacyOverlays,
      legacyData: legacy.data,
    });
  }, [live, legacy.data, legacySamples, legacyOverlays, anchorClock, addPoints]);

  useLegacyMonitorSocket(legacySamples && legacy.data !== undefined, addPoints);

  useEffect(() => {
    if (!live) return;
    const timer = window.setInterval(() => {
      if (!document.hidden) {
        addPoints([]);
        controllerRef.current?.tick();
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
