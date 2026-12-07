import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { useEvents } from '../lib/events';
import { useLiveState } from '../lib/liveState';
import { isMachineNotFoundError, isNoBackendError } from '../lib/watchdogLive';

function maxTimestampMs(m) {
  if (!m) return 0;
  const times = [m.updated_at, m.last_seen, m.public_ip_at, m.disk?.updated_at];
  let best = 0;
  for (const iso of times) {
    if (!iso) continue;
    const ms = Date.parse(iso);
    if (Number.isFinite(ms) && ms > best) best = ms;
  }
  return best;
}

/**
 * Live-data hook for a single machine's details drawer.
 * Seeds immediately from listMachine, subscribes to the scoped watchdog.machine
 * live stream on supported servers, and falls back independently to legacy
 * /api/machines/{id} + /ws/events + /ws/watchdog on older servers.
 */
export function useMachineDetails(machineId, listMachine) {
  const detail = useLiveState(
    'watchdog.machine',
    machineId ? { scope: machineId } : undefined,
    { enabled: Boolean(machineId) }
  );

  const [legacyRemovedFor, setLegacyRemovedFor] = useState('');
  const activeIdRef = useRef(machineId);
  activeIdRef.current = machineId;
  const debounceRef = useRef(0);

  useEffect(() => {
    setLegacyRemovedFor('');
    return () => {
      if (debounceRef.current) {
        window.clearTimeout(debounceRef.current);
        debounceRef.current = 0;
      }
    };
  }, [machineId]);

  const detailData = machineId ? detail.data : undefined;
  const isLegacy = Boolean(machineId && detailData?.legacy);
  const hasLegacyWatchdog = Boolean(isLegacy && detailData?.watchdog);

  const refresh = useCallback(() => {
    return activeIdRef.current ? detail.refresh() : Promise.resolve();
  }, [detail.refresh]);

  const refreshSoon = useCallback(() => {
    if (debounceRef.current) window.clearTimeout(debounceRef.current);
    debounceRef.current = window.setTimeout(() => {
      debounceRef.current = 0;
      refresh();
    }, 150);
  }, [refresh]);

  // Legacy-only /ws/events fallback for unsupported servers.
  useEvents(
    (msg) => {
      if (!isLegacy || !machineId || !msg) return;
      if (msg.type === 'machine_removed' && msg.on === machineId) {
        setLegacyRemovedFor(machineId);
        return;
      }
      if (msg.type === 'machine' && msg.machine?.id === machineId) {
        refreshSoon();
      }
    },
    () => {
      if (isLegacy && machineId) refresh();
    }
  );

  // Legacy-only /ws/watchdog socket when watchdog state is active on an unsupported server.
  useEffect(() => {
    if (!hasLegacyWatchdog) return undefined;
    let closed = false;
    let attempt = 0;
    let timer = 0;
    let ws = null;

    function connect() {
      if (closed) return;
      const proto = window.location.protocol === 'https:' ? 'wss://' : 'ws://';
      ws = new WebSocket(`${proto}${window.location.host}/ws/watchdog`);
      ws.onopen = () => {
        const again = attempt > 0;
        attempt = 0;
        if (again) refresh();
      };
      ws.onmessage = (ev) => {
        let m;
        try {
          m = JSON.parse(ev.data);
        } catch {
          return;
        }
        if (m && m.type === 'event' && (!m.event?.machine || m.event.machine === machineId)) {
          refreshSoon();
        }
      };
      ws.onclose = () => {
        if (closed) return;
        attempt += 1;
        timer = window.setTimeout(connect, Math.min(10000, 500 * attempt));
      };
    }

    connect();
    return () => {
      closed = true;
      if (timer) window.clearTimeout(timer);
      if (ws) ws.close();
    };
  }, [hasLegacyWatchdog, machineId, refresh, refreshSoon]);

  const listed = useMemo(
    () => (machineId && listMachine?.id === machineId ? listMachine : null),
    [machineId, listMachine]
  );

  const legacyDeleted = Boolean(
    machineId &&
      (isMachineNotFoundError(detail.error) ||
        legacyRemovedFor === machineId ||
        (isLegacy && detailData && !detailData.machine))
  );
  const liveDeleted = Boolean(machineId && detail.status === 'ready' && detailData?.present === false);
  const notFound = liveDeleted || legacyDeleted;
  const unavailable503 = Boolean(
    machineId && (detail.status === 'unavailable' || detail.status === 'stale') && isNoBackendError(detail.error)
  );
  const loading = Boolean(machineId && detail.status === 'loading' && !notFound);
  const watchdog = !machineId || notFound || unavailable503 ? null : detailData?.watchdog || null;
  const serverVersion = machineId && detailData?.server_version ? detailData.server_version : '';
  const error = !machineId
    ? ''
    : notFound
      ? 'This machine is no longer in the registry.'
      : unavailable503
        ? ''
        : detail.status === 'unavailable'
          ? detail.error || 'Could not load machine details'
          : '';

  const machine = useMemo(() => {
    if (!machineId) return null;
    const detailMachine = detailData?.machine?.id === machineId ? detailData.machine : null;
    if (notFound) return listed || detailMachine;
    if (detail.status === 'ready' && detailMachine) return detailMachine;
    if (!detailMachine) return listed;
    if (!listed) return detailMachine;
    return maxTimestampMs(listed) > maxTimestampMs(detailMachine) ? listed : detailMachine;
  }, [machineId, detail.status, detailData, listed, notFound]);

  return { machine, watchdog, serverVersion, loading, error, notFound, refresh };
}
