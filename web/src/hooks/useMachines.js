import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { useLiveState } from '../lib/liveState';
import { isNoBackendError } from '../lib/watchdogLive';

const EMPTY_MACHINES = Object.freeze([]);
const EMPTY_SUMMARY = Object.freeze({
  workers: 0,
  workers_online: 0,
  monitors: 0,
  monitors_online: 0,
  needs_attention: [],
  disk_warn: [],
  disk_critical: [],
});

/**
 * Live-data hook for the Machines registry.
 * Subscribes to T-0133's shared `machines` stream (with legacy /api/machines +
 * /ws/events fallback inside liveStore) and keeps a local 30s tick for
 * relative timestamps without HTTP polling.
 */
export function useMachines() {
  const live = useLiveState('machines');
  const [, setTick] = useState(0);
  const pausedRef = useRef(false);

  useEffect(() => {
    const iv = window.setInterval(() => {
      setTick((t) => t + 1);
    }, 30000);
    return () => window.clearInterval(iv);
  }, []);

  const noBackend = Boolean(
    (live.status === 'unavailable' || live.status === 'stale') && isNoBackendError(live.error)
  );
  const machines = noBackend ? EMPTY_MACHINES : (live.data?.machines ?? EMPTY_MACHINES);
  const fetchedSummary = noBackend ? EMPTY_SUMMARY : (live.data?.summary || EMPTY_SUMMARY);
  const serverVersion = noBackend ? '' : (live.data?.server_version || '');
  const loading = !noBackend && live.status === 'loading' && live.data === undefined;
  const error = noBackend
    ? ''
    : live.status === 'unavailable' && live.data === undefined
      ? live.error || 'Could not load machines'
      : live.status === 'stale' && live.error && live.error !== 'events_unavailable'
        ? live.error
        : '';

  // Counts always describe the accepted rows; the other summary fields come from stream metadata.
  const summary = useMemo(() => {
    const counts = { workers: 0, workers_online: 0, monitors: 0, monitors_online: 0 };
    for (const machine of machines) {
      if (machine.removed) continue;
      if (machine.role === 'worker') {
        counts.workers += 1;
        if (machine.state === 'online') counts.workers_online += 1;
      } else if (machine.role === 'monitor') {
        counts.monitors += 1;
        if (machine.state === 'online') counts.monitors_online += 1;
      }
    }
    return { ...fetchedSummary, ...counts };
  }, [machines, fetchedSummary]);

  const liveRefresh = live.refresh;
  const refresh = useCallback(
    ({ ignorePause = false } = {}) => {
      if (pausedRef.current && !ignorePause) return Promise.resolve();
      return liveRefresh();
    },
    [liveRefresh]
  );

  const setRefreshPaused = useCallback((paused) => {
    pausedRef.current = paused;
  }, []);

  return { machines, summary, serverVersion, noBackend, error, loading, refresh, setRefreshPaused };
}
