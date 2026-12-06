import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { api } from '../lib/api';
import { useEvents } from '../lib/events';

const EMPTY_SUMMARY = {
  workers: 0,
  workers_online: 0,
  monitors: 0,
  monitors_online: 0,
  needs_attention: [],
  disk_warn: [],
  disk_critical: [],
};

/**
 * Live-data hook for the Machines registry.
 * Loads GET /api/machines, subscribes to /ws/events ("machine" events + reconnect),
 * and ticks every 15s so relative timestamps stay current.
 */
export function useMachines() {
  const [machines, setMachines] = useState([]);
  const [fetchedSummary, setSummary] = useState(EMPTY_SUMMARY);
  const [serverVersion, setServerVersion] = useState('');
  const [noBackend, setNoBackend] = useState(false);
  const [error, setError] = useState('');
  const [loading, setLoading] = useState(true);
  const [, setTick] = useState(0);

  const debounceRef = useRef(0);
  const pausedRef = useRef(false);

  // Counts always describe the accepted rows; the other summary fields remain GET-owned.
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

  const refresh = useCallback(async ({ ignorePause = false } = {}) => {
    if (pausedRef.current && !ignorePause) return;
    const r = await api('GET', '/api/machines');
    setLoading(false);
    if (r.status === 503) {
      setNoBackend(true);
      setError('');
      setMachines([]);
      setSummary(EMPTY_SUMMARY);
      setServerVersion('');
      return;
    }
    if (!r.ok) {
      setError(r.data.error || `Could not load machines (${r.status})`);
      return;
    }
    setNoBackend(false);
    setError('');
    setMachines(Array.isArray(r.data.machines) ? r.data.machines : []);
    setSummary(r.data.summary || EMPTY_SUMMARY);
    setServerVersion(r.data.server_version || '');
  }, []);

  const refreshSoon = useCallback(() => {
    if (debounceRef.current) window.clearTimeout(debounceRef.current);
    debounceRef.current = window.setTimeout(() => {
      debounceRef.current = 0;
      refresh();
    }, 150);
  }, [refresh]);

  useEffect(() => {
    refresh({ ignorePause: true });
    const iv = window.setInterval(() => {
      setTick((t) => t + 1);
      refresh({ ignorePause: true });
    }, 15000);
    return () => {
      window.clearInterval(iv);
      if (debounceRef.current) window.clearTimeout(debounceRef.current);
    };
  }, [refresh]);

  useEvents(
    (msg) => {
      if (msg && msg.type === 'machine') {
        if (msg.machine && msg.machine.id) {
          setMachines((prev) => {
            const idx = prev.findIndex((x) => x.id === msg.machine.id);
            if (idx === -1) return [...prev, msg.machine];
            const next = prev.slice();
            next[idx] = msg.machine;
            return next;
          });
        }
        refreshSoon();
      } else if (msg && msg.type === 'machine_removed') {
        setMachines((prev) => prev.filter((machine) => machine.id !== msg.on));
      }
    },
    () => refresh({ ignorePause: true })
  );

  const setRefreshPaused = useCallback((paused) => {
    pausedRef.current = paused;
  }, []);

  return { machines, summary, serverVersion, noBackend, error, loading, refresh, setRefreshPaused };
}
