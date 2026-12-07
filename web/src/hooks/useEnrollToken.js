import { useEffect, useRef } from 'react';
import { api } from '../lib/api';
import '../lib/enrollLive';
import { useLiveState } from '../lib/liveState';

/**
 * Observe only the current pending token via private `enroll.token` live stream,
 * falling back to the sole legacy polling adapter when the topic is unsupported
 * or when a legacy mint response has no observation handle.
 */
export function useEnrollToken({ code, handle, active, onOutcome }) {
  const liveEnabled = Boolean(active && handle);
  const tokenLive = useLiveState(
    'enroll.token',
    handle ? { handle } : undefined,
    { enabled: liveEnabled }
  );

  const onOutcomeRef = useRef(onOutcome);
  onOutcomeRef.current = onOutcome;
  const activeKeyRef = useRef('');
  const currentKey = active ? `${code}\0${handle}` : '';
  activeKeyRef.current = currentKey;

  useEffect(() => {
    if (!liveEnabled) return;
    const st = tokenLive.data?.state;
    if (st === 'used') {
      if (activeKeyRef.current === currentKey) {
        onOutcomeRef.current?.({ state: 'used', machineId: tokenLive.data.machine_id || '' }, { legacy: false });
      }
    } else if (st === 'expired') {
      if (activeKeyRef.current === currentKey) {
        onOutcomeRef.current?.({ state: 'expired' }, { legacy: false });
      }
    }
  }, [liveEnabled, currentKey, tokenLive.data]);

  const useLegacy = Boolean(active && code && (!handle || tokenLive.error === 'unsupported_stream'));

  useEffect(() => {
    if (!useLegacy) return undefined;
    let cancelled = false;
    const ctl = new AbortController();
    const myKey = currentKey;

    async function check() {
      const r = await api('GET', `/api/enroll/tokens/${encodeURIComponent(code)}`, undefined, {
        signal: ctl.signal,
      });
      if (cancelled || activeKeyRef.current !== myKey || !r.ok) return;
      if (r.data?.state === 'used') {
        onOutcomeRef.current?.({ state: 'used', machineId: r.data.machine_id || '' }, { legacy: true });
      } else if (r.data?.state === 'expired') {
        onOutcomeRef.current?.({ state: 'expired' }, { legacy: true });
      }
    }

    check();
    const iv = window.setInterval(check, 3000);
    return () => {
      cancelled = true;
      ctl.abort();
      window.clearInterval(iv);
    };
  }, [useLegacy, code, currentKey]);
}
