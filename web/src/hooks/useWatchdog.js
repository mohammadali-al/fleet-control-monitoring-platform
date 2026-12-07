import { useCallback, useEffect, useRef } from 'react';
import { useEvents } from '../lib/events';
import { useLiveState } from '../lib/liveState';
import { isNoBackendError } from '../lib/watchdogLive';

/**
 * Shared live-state hook for the Watchdog page.
 * Uses watchdog.hosts, watchdog.events and watchdog.policy streams on supported
 * servers and falls back independently per topic (plus /ws/watchdog) on legacy servers.
 */
export function useWatchdog() {
  const hostsLive = useLiveState('watchdog.hosts');
  const eventsLive = useLiveState('watchdog.events');
  const policyLive = useLiveState('watchdog.policy');

  const hostsNoBackend =
    (hostsLive.status === 'unavailable' || hostsLive.status === 'stale') &&
    isNoBackendError(hostsLive.error);
  const eventsNoBackend =
    (eventsLive.status === 'unavailable' || eventsLive.status === 'stale') &&
    isNoBackendError(eventsLive.error);
  const policyNoBackend =
    (policyLive.status === 'unavailable' || policyLive.status === 'stale') &&
    isNoBackendError(policyLive.error);
  const noBackend = Boolean(
    hostsNoBackend || eventsNoBackend || (policyNoBackend && hostsLive.data === undefined)
  );

  const legacyHosts = Boolean(hostsLive.data?.legacy);
  const legacyEvents = Boolean(eventsLive.data?.legacy);
  const legacyAny = legacyHosts || legacyEvents;

  const debounceRef = useRef(0);
  const legacyHostsRef = useRef(legacyHosts);
  const legacyEventsRef = useRef(legacyEvents);
  const hostsRefreshRef = useRef(hostsLive.refresh);
  const eventsRefreshRef = useRef(eventsLive.refresh);
  legacyHostsRef.current = legacyHosts;
  legacyEventsRef.current = legacyEvents;
  hostsRefreshRef.current = hostsLive.refresh;
  eventsRefreshRef.current = eventsLive.refresh;

  const refreshLegacyTopics = useCallback(() => {
    if (legacyHostsRef.current) hostsRefreshRef.current();
    if (legacyEventsRef.current) eventsRefreshRef.current();
  }, []);

  const refreshLegacySoon = useCallback(() => {
    if (!legacyHostsRef.current && !legacyEventsRef.current) return;
    if (debounceRef.current) window.clearTimeout(debounceRef.current);
    debounceRef.current = window.setTimeout(() => {
      debounceRef.current = 0;
      refreshLegacyTopics();
    }, 300);
  }, [refreshLegacyTopics]);

  useEffect(() => () => {
    if (debounceRef.current) {
      window.clearTimeout(debounceRef.current);
      debounceRef.current = 0;
    }
  }, []);

  useEvents(
    (msg) => {
      if (legacyAny && msg && msg.type === 'machine') refreshLegacySoon();
    },
    () => {
      if (legacyAny) refreshLegacyTopics();
    }
  );

  // Legacy /ws/watchdog socket is opened only when hosts or events fell back to legacy mode.
  useEffect(() => {
    if (!legacyAny || noBackend) return undefined;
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
        if (again) refreshLegacyTopics();
      };
      ws.onmessage = (ev) => {
        let m;
        try {
          m = JSON.parse(ev.data);
        } catch {
          return;
        }
        if (m && m.type === 'event') refreshLegacySoon();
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
  }, [legacyAny, noBackend, refreshLegacyTopics, refreshLegacySoon]);

  return {
    noBackend,
    hostsLoaded: hostsLive.status !== 'loading',
    hostsError:
      hostsLive.status === 'unavailable' && hostsLive.data === undefined && !noBackend
        ? hostsLive.error || 'The watchdog data is unavailable.'
        : '',
    summary: noBackend ? null : hostsLive.data?.summary ?? null,
    policyMeta: noBackend ? {} : hostsLive.data?.policy ?? {},
    hosts: noBackend ? [] : hostsLive.data?.hosts ?? [],
    eventsError:
      eventsLive.status === 'unavailable' && eventsLive.data === undefined && !noBackend
        ? eventsLive.error || 'Unavailable.'
        : '',
    eventsHistoryGap: eventsLive.error === 'history_expired',
    events: noBackend ? [] : eventsLive.data?.events ?? [],
    policyDoc: noBackend ? null : policyLive.data ?? null,
    policyUnavailable: policyLive.status === 'unavailable' && !noBackend ? policyLive.error || 'The policy is unavailable.' : '',
    refreshHosts: hostsLive.refresh,
    refreshEvents: eventsLive.refresh,
    refreshPolicy: policyLive.refresh,
  };
}
