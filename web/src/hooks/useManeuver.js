import { useCallback, useContext, useMemo } from 'react';
import { api } from '../lib/api';
import { LiveStateContext, useLiveState } from '../lib/liveState';
import { deriveViewStatus, reconcileTopic, registerPlanningAdapters } from '../lib/livePlanning';

registerPlanningAdapters();

const EMPTY_LIST = [];
const selectManeuvers = (d) => d.maneuvers;
const selectRuns = (d) => d.runs;

/**
 * Live-data hook for Maneuver definitions and synchronized execution runs.
 * Reuses the shared maneuver.definitions and maneuver.runs live-state entries
 * (with automatic legacy fallback on older servers).
 */
export function useManeuver() {
  const store = useContext(LiveStateContext);
  const maneuversView = useLiveState('maneuver.definitions', undefined, { select: selectManeuvers });
  const runsView = useLiveState('maneuver.runs', undefined, { select: selectRuns });

  const maneuvers = maneuversView.data ?? EMPTY_LIST;
  const runs = runsView.data ?? EMPTY_LIST;

  const { noBackend, error, loading } = useMemo(
    () => deriveViewStatus(maneuversView, 'maneuvers'),
    [maneuversView]
  );

  const refresh = useCallback(
    () => Promise.all([maneuversView.refresh(), runsView.refresh()]),
    [maneuversView.refresh, runsView.refresh]
  );

  const createManeuver = useCallback(async (payload) => {
    const r = await api('POST', '/api/maneuvers', payload);
    if (r.ok) {
      const saved = r.data?.maneuver;
      await reconcileTopic(store, 'maneuver.definitions', maneuversView.refresh, (data) =>
        Boolean(saved?.id && data?.maneuvers?.some((m) => m.id === saved.id && m.updated_at === saved.updated_at))
      );
    }
    return r;
  }, [store, maneuversView.refresh]);

  const updateManeuver = useCallback(async (id, payload) => {
    const r = await api('PUT', `/api/maneuvers/${encodeURIComponent(id)}`, payload);
    if (r.ok) {
      const saved = r.data?.maneuver;
      await reconcileTopic(store, 'maneuver.definitions', maneuversView.refresh, (data) =>
        Boolean(saved?.id && data?.maneuvers?.some((m) => m.id === saved.id && m.updated_at === saved.updated_at))
      );
    }
    return r;
  }, [store, maneuversView.refresh]);

  const duplicateManeuver = useCallback(async (id, name) => {
    const r = await api('POST', `/api/maneuvers/${encodeURIComponent(id)}/duplicate`, name ? { name } : {});
    if (r.ok) {
      const saved = r.data?.maneuver;
      await reconcileTopic(store, 'maneuver.definitions', maneuversView.refresh, (data) =>
        Boolean(saved?.id && data?.maneuvers?.some((m) => m.id === saved.id))
      );
    }
    return r;
  }, [store, maneuversView.refresh]);

  const deleteManeuver = useCallback(async (id) => {
    const r = await api('DELETE', `/api/maneuvers/${encodeURIComponent(id)}`, {});
    if (r.ok) {
      await reconcileTopic(store, 'maneuver.definitions', maneuversView.refresh, (data) =>
        Boolean(data?.maneuvers && !data.maneuvers.some((m) => m.id === id))
      );
    }
    return r;
  }, [store, maneuversView.refresh]);

  const previewManeuver = useCallback(async (payload) => {
    return api('POST', '/api/maneuvers/preview', payload);
  }, []);

  const startManeuver = useCallback(async (id, opts = {}) => {
    const r = await api('POST', `/api/maneuvers/${encodeURIComponent(id)}/start`, opts);
    if (r.ok && r.data?.run?.run_id) {
      const run = r.data.run;
      await reconcileTopic(store, 'maneuver.runs', runsView.refresh, (data) =>
        Boolean(data?.runs?.some((item) => item.run_id === run.run_id))
      );
    }
    return r;
  }, [store, runsView.refresh]);

  const stopManeuver = useCallback(async (runId) => {
    const r = await api('POST', `/api/maneuvers/runs/${encodeURIComponent(runId)}/stop`, {});
    if (r.ok && r.data?.run?.run_id) {
      const run = r.data.run;
      await reconcileTopic(store, 'maneuver.runs', runsView.refresh, (data) =>
        Boolean(data?.runs?.some((item) => item.run_id === run.run_id && item.updated_at === run.updated_at))
      );
    }
    return r;
  }, [store, runsView.refresh]);

  return {
    maneuvers,
    runs,
    noBackend,
    error,
    loading,
    refresh,
    createManeuver,
    updateManeuver,
    duplicateManeuver,
    deleteManeuver,
    previewManeuver,
    startManeuver,
    stopManeuver,
  };
}
