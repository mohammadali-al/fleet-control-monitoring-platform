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

function mergeMachines(prev, fetched, protectedIds) {
  const currentById = new Map(prev.map((machine) => [machine.id, machine]));
  const fetchedIds = new Set(fetched.map((machine) => machine.id));
  const next = [];
  for (const machine of fetched) {
    if (!protectedIds.has(machine.id)) {
      next.push(machine);
    } else if (currentById.has(machine.id)) {
      next.push(currentById.get(machine.id));
    }
  }
  for (const machine of prev) {
    if (!fetchedIds.has(machine.id) && protectedIds.has(machine.id)) next.push(machine);
  }
  return next;
}

/**
 * Live-data hook for the Machines registry.
 * Loads GET /api/machines, subscribes to /ws/events (machine pushes + hello resync),
 * and uses a 30s safety poll that also keeps relative timestamps current.
 */
export function useMachines() {
  const [machines, setMachines] = useState([]);
  const [fetchedSummary, setSummary] = useState(EMPTY_SUMMARY);
  const [serverVersion, setServerVersion] = useState('');
  const [noBackend, setNoBackend] = useState(false);
  const [error, setError] = useState('');
  const [loading, setLoading] = useState(true);
  const [, setTick] = useState(0);

  const pausedRef = useRef(false);
  const seqRef = useRef(0);
  const touchRef = useRef(new Map());
  const reqRef = useRef(0);
  const appliedReqRef = useRef(0);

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
    const myReq = ++reqRef.current;
    const issued = seqRef.current;
    const r = await api('GET', '/api/machines');
    if (myReq <= appliedReqRef.current) return;
    appliedReqRef.current = myReq;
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
    const g = Array.isArray(r.data.machines) ? r.data.machines : [];
    // Capture protection before pruning; React may defer or replay the pure merge.
    const protectedIds = new Set();
    for (const [id, seq] of touchRef.current) {
      if (seq > issued) protectedIds.add(id);
      else touchRef.current.delete(id);
    }
    setMachines((prev) => mergeMachines(prev, g, protectedIds));
    setSummary(r.data.summary || EMPTY_SUMMARY);
    setServerVersion(r.data.server_version || '');
  }, []);

  useEffect(() => {
    refresh({ ignorePause: true });
    const iv = window.setInterval(() => {
      setTick((t) => t + 1);
      refresh({ ignorePause: true });
    }, 30000);
    return () => window.clearInterval(iv);
  }, [refresh]);

  useEvents(
    (msg) => {
      if (msg && msg.type === 'machine') {
        if (msg.machine && msg.machine.id) {
          const s = ++seqRef.current;
          touchRef.current.set(msg.machine.id, s);
          setMachines((prev) => {
            const idx = prev.findIndex((x) => x.id === msg.machine.id);
            if (idx === -1) return [...prev, msg.machine];
            const next = prev.slice();
            next[idx] = msg.machine;
            return next;
          });
        }
      } else if (msg && msg.type === 'machine_removed') {
        const s = ++seqRef.current;
        touchRef.current.set(msg.on, s);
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
