import { useCallback, useContext, useEffect, useMemo, useRef, useState } from 'react';
import { api } from '../lib/api';
import {
  isEvidenceNoBackendError,
  reconcileEvidenceTopic,
  registerEvidenceAdapters,
  syncSignature,
} from '../lib/evidenceLive';
import { useEvents } from '../lib/events';
import { LiveStateContext, useLiveState } from '../lib/liveState';

registerEvidenceAdapters();

const EMPTY_LIST = [];

/**
 * Shared live-state hook for the Evidence page.
 * Subscribes to evidence.sync, filtered evidence.sessions, and scoped
 * evidence.manifest on supported servers, retaining per-topic legacy
 * fallbacks only for unsupported topics.
 */
export function useEvidence({ q = '', machine = '', kind = '', manifestMachine = '' } = {}) {
  const store = useContext(LiveStateContext);

  const syncLive = useLiveState('evidence.sync');
  const sessionsParams = useMemo(() => ({ q, machine, kind }), [q, machine, kind]);
  const sessionsLive = useLiveState('evidence.sessions', sessionsParams);
  const manifestParams = useMemo(
    () => (manifestMachine ? { machine: manifestMachine } : undefined),
    [manifestMachine]
  );
  const manifestLive = useLiveState('evidence.manifest', manifestParams, {
    enabled: Boolean(manifestMachine),
  });

  const syncNoBackend =
    (syncLive.status === 'unavailable' || syncLive.status === 'stale') &&
    syncLive.data === undefined &&
    isEvidenceNoBackendError(syncLive.error);
  const sessionsNoBackend =
    (sessionsLive.status === 'unavailable' || sessionsLive.status === 'stale') &&
    sessionsLive.data === undefined &&
    isEvidenceNoBackendError(sessionsLive.error);
  const manifestNoBackend =
    Boolean(manifestMachine) &&
    (manifestLive.status === 'unavailable' || manifestLive.status === 'stale') &&
    manifestLive.data === undefined &&
    isEvidenceNoBackendError(manifestLive.error);
  const archiveNoBackend = Boolean(syncNoBackend || sessionsNoBackend || manifestNoBackend);

  const syncLoaded = syncLive.status !== 'loading';
  const syncError =
    !archiveNoBackend && syncLive.status === 'unavailable' && syncLive.data === undefined
      ? syncLive.error || 'Sync status is unavailable.'
      : '';
  const syncWorkers = archiveNoBackend ? EMPTY_LIST : syncLive.data?.workers ?? EMPTY_LIST;
  const diskInfo = archiveNoBackend ? null : syncLive.data?.disk ?? null;

  const sessionsLoaded = sessionsLive.status !== 'loading';
  const sessionsError =
    !archiveNoBackend && sessionsLive.status === 'unavailable' && sessionsLive.data === undefined
      ? sessionsLive.error === 'unsupported_scope'
        ? 'Search filter is too long.'
        : sessionsLive.error || 'The archive could not be read.'
      : '';
  const sessions = archiveNoBackend ? EMPTY_LIST : sessionsLive.data?.sessions ?? EMPTY_LIST;

  const manifestLoaded = Boolean(manifestMachine) && manifestLive.status !== 'loading';
  const manifestError =
    !manifestMachine || archiveNoBackend
      ? ''
      : manifestLive.status === 'unavailable' && manifestLive.data === undefined
        ? manifestLive.error === 'scope_unavailable'
          ? 'unknown machine in the archive'
          : manifestLive.error || 'Unavailable.'
        : '';
  const manifestSegments =
    !manifestMachine || archiveNoBackend || manifestError
      ? EMPTY_LIST
      : manifestLive.data?.segments ?? EMPTY_LIST;

  const legacySync = Boolean(syncLive.data?.legacy);
  const legacySessions = Boolean(sessionsLive.data?.legacy);
  const legacyManifest = Boolean(manifestMachine && manifestLive.data?.legacy);
  const legacyAny = legacySync || legacySessions;

  const [legacyPullRequested, setLegacyPullRequested] = useState(false);
  const legacyAnyPulling = legacySync && syncWorkers.some((w) => w.sync && w.sync.state === 'pulling');
  const legacyPollingSync = legacySync && (legacyPullRequested || legacyAnyPulling);

  const legacyEventDebounceRef = useRef(0);
  const wasLegacyPullingRef = useRef(false);
  const legacySyncRef = useRef(legacySync);
  const legacySessionsRef = useRef(legacySessions);
  const legacyManifestRef = useRef(legacyManifest);
  const manifestMachineRef = useRef(manifestMachine);
  const syncRefreshRef = useRef(syncLive.refresh);
  const sessionsRefreshRef = useRef(sessionsLive.refresh);
  const manifestRefreshRef = useRef(manifestLive.refresh);

  legacySyncRef.current = legacySync;
  legacySessionsRef.current = legacySessions;
  legacyManifestRef.current = legacyManifest;
  manifestMachineRef.current = manifestMachine;
  syncRefreshRef.current = syncLive.refresh;
  sessionsRefreshRef.current = sessionsLive.refresh;
  manifestRefreshRef.current = manifestLive.refresh;

  const refreshLegacyTopics = useCallback(() => {
    if (legacySyncRef.current) syncRefreshRef.current();
    if (legacySessionsRef.current) sessionsRefreshRef.current();
  }, []);

  const refreshLegacySoon = useCallback(() => {
    if (!legacySyncRef.current && !legacySessionsRef.current) return;
    if (legacyEventDebounceRef.current) window.clearTimeout(legacyEventDebounceRef.current);
    legacyEventDebounceRef.current = window.setTimeout(() => {
      legacyEventDebounceRef.current = 0;
      refreshLegacyTopics();
    }, 250);
  }, [refreshLegacyTopics]);

  useEffect(() => () => {
    if (legacyEventDebounceRef.current) {
      window.clearTimeout(legacyEventDebounceRef.current);
      legacyEventDebounceRef.current = 0;
    }
  }, []);

  // Legacy-only event fallback: on supported live streams, pushes already update
  // affected rows without broad browser refresh GETs.
  useEvents(
    (msg) => {
      if (!legacyAny || !msg) return;
      if (msg.type === 'machine' || (msg.type === 'command' && msg.event === 'exited')) {
        refreshLegacySoon();
      }
    },
    () => {
      if (legacyAny) refreshLegacyTopics();
    }
  );

  // Legacy-only 2s pull poll and cascading refreshes while a pull runs.
  useEffect(() => {
    if (!legacySync) {
      wasLegacyPullingRef.current = false;
      setLegacyPullRequested(false);
      return undefined;
    }
    if (legacyAnyPulling) {
      setLegacyPullRequested(false);
      if (legacySessionsRef.current) sessionsRefreshRef.current();
    } else if (wasLegacyPullingRef.current) {
      if (legacySessionsRef.current) sessionsRefreshRef.current();
      if (legacyManifestRef.current && manifestMachineRef.current) manifestRefreshRef.current();
    }
    wasLegacyPullingRef.current = legacyAnyPulling;
    return undefined;
  }, [legacySync, legacyAnyPulling]);

  useEffect(() => {
    if (!legacyPollingSync) return undefined;
    const iv = window.setInterval(() => {
      syncRefreshRef.current();
    }, 2000);
    return () => window.clearInterval(iv);
  }, [legacyPollingSync]);

  const reconcileSyncTab = useCallback(() => {
    const tasks = [reconcileEvidenceTopic(store, 'evidence.sync', undefined, syncLive.refresh)];
    if (manifestMachine) {
      tasks.push(
        reconcileEvidenceTopic(store, 'evidence.manifest', { machine: manifestMachine }, manifestLive.refresh)
      );
    }
    return Promise.all(tasks);
  }, [store, syncLive.refresh, manifestMachine, manifestLive.refresh]);

  const pullEvidence = useCallback(
    async (targetMachine) => {
      const prevSyncByMachine = new Map(
        syncWorkers.map((w) => [w.machine, syncSignature(w.sync)])
      );
      const r = await api('POST', '/api/evidence/pull', targetMachine ? { machine: targetMachine } : {});
      const res = Array.isArray(r.data?.results) ? r.data.results : [];
      const startedIds = res.filter((x) => x.started).map((x) => x.machine);

      if (legacySyncRef.current && startedIds.length > 0) {
        setLegacyPullRequested(true);
      }

      await reconcileEvidenceTopic(
        store,
        'evidence.sync',
        undefined,
        syncLive.refresh,
        (data, view) => {
          if (data?.legacy) return false;
          if (view?.status !== 'ready') return false;
          if (startedIds.length === 0) return true;
          const workers = Array.isArray(data?.workers) ? data.workers : [];
          return startedIds.every((id) => {
            const row = workers.find((w) => w.machine === id);
            if (!row) return false;
            return row.sync?.state === 'pulling' || syncSignature(row.sync) !== prevSyncByMachine.get(id);
          });
        }
      );

      if (legacyManifestRef.current && manifestMachineRef.current) {
        await reconcileEvidenceTopic(
          store,
          'evidence.manifest',
          { machine: manifestMachineRef.current },
          manifestLive.refresh
        );
      }
      return r;
    },
    [store, syncWorkers, syncLive.refresh, manifestLive.refresh]
  );

  return {
    archiveNoBackend,
    sessions,
    sessionsLoaded,
    sessionsError,
    syncWorkers,
    syncLoaded,
    syncError,
    diskInfo,
    manifestSegments,
    manifestLoaded,
    manifestError,
    reconcileSyncTab,
    pullEvidence,
  };
}
