import { createContext, useContext, useEffect, useRef } from 'react';
import { createLiveStore } from './liveStore.js';
import { LiveStateContext } from './liveState.jsx';

const EventsContext = createContext(null);

/**
 * Maintains a single /ws/events WebSocket connection at the persistent shell
 * level with exponential-capped reconnect so route changes never drop events.
 * Dispatches (re)connect/resync on hello, once per connection including the first.
 */
export function EventsProvider({ children }) {
  const eventListeners = useRef(new Set());
  const reconnectListeners = useRef(new Set());
  const liveStore = useRef(null);
  if (!liveStore.current) {
    liveStore.current = createLiveStore({ isVisible: () => document.visibilityState !== 'hidden' });
  }

  useEffect(() => {
    let closed = false;
    let attempt = 0;
    let timer = 0;
    let ws = null;
    const store = liveStore.current;
    const encoder = new TextEncoder();
    store.start();
    document.addEventListener('visibilitychange', store.visibilityChanged);

    function connect() {
      if (closed) return;
      const proto = window.location.protocol === 'https:' ? 'wss://' : 'ws://';
      const connection = new WebSocket(`${proto}${window.location.host}/ws/events?live=1`);
      ws = connection;
      let resynced = false;
      store.connect(connection, (message) => {
        if (connection.readyState !== WebSocket.OPEN || connection.bufferedAmount > 256 * 1024) {
          connection.close();
          return false;
        }
        connection.send(JSON.stringify(message));
        return true;
      }, () => connection.close());

      connection.onopen = () => {
        attempt = 0;
      };

      connection.onmessage = (ev) => {
        if (closed || ws !== connection) return;
        let msg;
        try {
          msg = JSON.parse(ev.data);
        } catch {
          return;
        }
        const isLive = typeof msg?.type === 'string' && msg.type.startsWith('live_');
        store.onMessage(connection, msg, isLive ? encoder.encode(ev.data).byteLength : 0);
        if (isLive) return;
        if (msg && msg.type === 'hello' && !resynced) {
          resynced = true;
          reconnectListeners.current.forEach((fn) => fn());
        }
        const legacy = msg?.type === 'hello' && msg.live ? { type: 'hello' } : msg;
        eventListeners.current.forEach((fn) => fn(legacy));
      };

      connection.onclose = (event) => {
        if (closed || ws !== connection) return;
        store.disconnect(connection, event.code === 1013);
        attempt += 1;
        timer = window.setTimeout(connect, Math.min(10000, 500 * attempt));
      };
    }

    connect();

    return () => {
      closed = true;
      document.removeEventListener('visibilitychange', store.visibilityChanged);
      store.stop();
      if (timer) window.clearTimeout(timer);
      if (ws) ws.close();
    };
  }, []);

  const registry = useRef({
    // onReconnect receives (re)connect/resync on hello, including the first connection.
    subscribe(onEvent, onReconnect) {
      if (onEvent) eventListeners.current.add(onEvent);
      if (onReconnect) reconnectListeners.current.add(onReconnect);
      return () => {
        if (onEvent) eventListeners.current.delete(onEvent);
        if (onReconnect) reconnectListeners.current.delete(onReconnect);
      };
    },
  });

  return (
    <EventsContext.Provider value={registry.current}>
      <LiveStateContext.Provider value={liveStore.current}>
        {children}
      </LiveStateContext.Provider>
    </EventsContext.Provider>
  );
}

/**
 * Subscribe to /ws/events messages and (re)connect/resync on hello.
 */
export function useEvents(onEvent, onReconnect) {
  const bus = useContext(EventsContext);
  const eventRef = useRef(onEvent);
  const reconnectRef = useRef(onReconnect);
  eventRef.current = onEvent;
  reconnectRef.current = onReconnect;

  useEffect(() => {
    if (!bus) return undefined;
    const handleEvent = (msg) => {
      if (eventRef.current) eventRef.current(msg);
    };
    const handleReconnect = () => {
      if (reconnectRef.current) reconnectRef.current();
    };
    return bus.subscribe(handleEvent, handleReconnect);
  }, [bus]);
}
