import { createContext, useCallback, useContext, useMemo, useSyncExternalStore } from 'react';
import { describeLiveKey } from './liveWire.js';
import { disabledLiveState, unsupportedLiveState } from './liveStore.js';

export const LiveStateContext = createContext(null);

/**
 * Status is loading, ready, stale, unavailable, or disabled. A ready empty
 * collection is authoritative. Stale data remains available through recovery.
 */
export function useLiveState(stream, params, { enabled = true, select } = {}) {
  const store = useContext(LiveStateContext);
  const description = describeLiveKey(stream, params);
  const key = description?.key;
  const desc = useMemo(() => description, [key]);

  const subscribe = useCallback((listener) => {
    return enabled && store && desc ? store.subscribe(desc, listener) : () => {};
  }, [store, desc, enabled]);
  const getSnapshot = useCallback(() => {
    if (!enabled) return disabledLiveState;
    return store?.getSnapshot(desc) ?? unsupportedLiveState;
  }, [store, desc, enabled]);
  const view = useSyncExternalStore(subscribe, getSnapshot, getSnapshot);
  const refresh = useCallback(() => {
    return enabled && store ? store.refresh(desc) : Promise.resolve();
  }, [store, desc, enabled]);

  return useMemo(() => ({
    ...view,
    data: select && view.data !== undefined ? select(view.data) : view.data,
    refresh,
  }), [view, select, refresh]);
}
