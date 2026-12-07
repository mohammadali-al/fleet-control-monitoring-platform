import { useCallback, useContext, useMemo } from 'react';
import { api } from '../lib/api';
import { LiveStateContext, useLiveState } from '../lib/liveState';
import { deriveViewStatus, reconcileTopic, registerPlanningAdapters } from '../lib/livePlanning';

registerPlanningAdapters();

const EMPTY_LIST = [];
const selectBaselineItems = (d) => d.items;

/**
 * Live-data hook for the global Baseline items library.
 * Shares the baseline.items live-state topic across Maneuver and Baseline pages,
 * with legacy fallback on older servers.
 */
export function useBaseline() {
  const store = useContext(LiveStateContext);
  const baselineView = useLiveState('baseline.items', undefined, { select: selectBaselineItems });

  const items = baselineView.data ?? EMPTY_LIST;
  const { noBackend, error, loading } = useMemo(
    () => deriveViewStatus(baselineView, 'baseline items'),
    [baselineView]
  );

  const createItem = useCallback(async (payload) => {
    const r = await api('POST', '/api/baseline', payload);
    if (r.ok) {
      const saved = r.data?.item;
      await reconcileTopic(store, 'baseline.items', baselineView.refresh, (data) =>
        Boolean(saved?.id && data?.items?.some((it) => it.id === saved.id && it.updated_at === saved.updated_at))
      );
    }
    return r;
  }, [store, baselineView.refresh]);

  const updateItem = useCallback(async (id, payload) => {
    const r = await api('PUT', `/api/baseline/${encodeURIComponent(id)}`, payload);
    if (r.ok) {
      const saved = r.data?.item;
      await reconcileTopic(store, 'baseline.items', baselineView.refresh, (data) =>
        Boolean(saved?.id && data?.items?.some((it) => it.id === saved.id && it.updated_at === saved.updated_at))
      );
    }
    return r;
  }, [store, baselineView.refresh]);

  const duplicateItem = useCallback(async (id, name) => {
    const body = name ? { name } : {};
    const r = await api('POST', `/api/baseline/${encodeURIComponent(id)}/duplicate`, body);
    if (r.ok) {
      const saved = r.data?.item;
      await reconcileTopic(store, 'baseline.items', baselineView.refresh, (data) =>
        Boolean(saved?.id && data?.items?.some((it) => it.id === saved.id))
      );
    }
    return r;
  }, [store, baselineView.refresh]);

  const deleteItem = useCallback(async (id) => {
    const r = await api('DELETE', `/api/baseline/${encodeURIComponent(id)}`, {});
    if (r.ok) {
      await reconcileTopic(store, 'baseline.items', baselineView.refresh, (data) =>
        Boolean(data?.items && !data.items.some((it) => it.id === id))
      );
    }
    return r;
  }, [store, baselineView.refresh]);

  const previewTemplate = useCallback(async (payload) => {
    return api('POST', '/api/baseline/preview', payload);
  }, []);

  return {
    items,
    noBackend,
    error,
    loading,
    refresh: baselineView.refresh,
    createItem,
    updateItem,
    duplicateItem,
    deleteItem,
    previewTemplate,
  };
}
