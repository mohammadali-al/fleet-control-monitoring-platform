import { useEffect, useMemo, useRef, useState } from 'react';
import { api } from './api.js';
import { useEvents } from './events.jsx';
import { useLiveState } from './liveState.jsx';
import { liveAdapters } from './liveWire.js';
import { outputBytes, outputNote, renderCommandOutput } from './commandOutput.js';

const EMPTY = Object.freeze([]);
const OUTPUT_BATCH = 8;
const OUTPUT_BATCHES = 14;
export const OUTPUT_CARD_LIMIT = OUTPUT_BATCH * OUTPUT_BATCHES;

liveAdapters['commands.list'] = {
  present(rows, meta) {
    const commands = Array.from(rows.values());
    commands.sort((a, b) => Date.parse(b.queued_at) - Date.parse(a.queued_at) ||
      a.session.localeCompare(b.session));
    return { commands, legacy: !!meta?.legacy };
  },
  legacy: {
    url: (scope) => scope === 'pty.active' ? '/api/commands?mode=pty&active=1' : '/api/commands?mode=oneshot',
    snapshot(data) {
      if (!Array.isArray(data.commands)) return null;
      return { rows: new Map(data.commands.map((row) => [row.session, row])), meta: { legacy: true } };
    },
    event: () => null,
  },
};

liveAdapters['commands.output'] = {
  present(rows) {
    const cuts = new Map();
    for (const [key, value] of rows) {
      if (!key.includes(':')) cuts.set(key, { head: value, records: [] });
    }
    for (const [key, value] of rows) {
      const separator = key.indexOf(':');
      if (separator >= 0) cuts.get(key.slice(0, separator))?.records.push(value);
    }
    for (const cut of cuts.values()) cut.records.sort((a, b) => a.start - b.start);
    return cuts;
  },
};

export function useCommandList(scope, onLegacyCommand) {
  const state = useLiveState('commands.list', { scope });
  const legacy = !!state.data?.legacy;
  const timer = useRef(0);

  // The old frames lack neighbor positions, retained history eviction and
  // socket revisions. Only the legacy adapter reconciles them against HTTP.
  useEvents((frame) => {
    if (!legacy || frame?.type !== 'command' ||
        frame.mode !== (scope === 'pty.active' ? 'pty' : 'oneshot')) return;
    onLegacyCommand?.(frame);
    if (!timer.current) {
      timer.current = window.setTimeout(() => {
        timer.current = 0;
        state.refresh();
      }, 120);
    }
  });
  useEffect(() => () => {
    window.clearTimeout(timer.current);
    timer.current = 0;
  }, [legacy]);
  return { ...state, legacy, commands: state.data?.commands ?? EMPTY };
}

function equalRecords(a, b) {
  return a.length === b.length && a.every((record, i) => record === b[i]);
}

function CommandOutputBatch({ scope, publish }) {
  const ids = useMemo(() => scope.split(','), [scope]);
  const live = useLiveState('commands.output', { scope });
  const previous = useRef(null);
  const legacy = live.error === 'unsupported_stream';
  const fallback = useLegacyOutput(ids, legacy);
  useEffect(() => {
    if (legacy) {
      publish(fallback);
      return;
    }
    if (!live.data) return;
    const cuts = new Map();
    for (const [id, cut] of live.data) {
      const prior = previous.current?.get(id);
      cuts.set(id, prior && prior.head === cut.head && equalRecords(prior.records, cut.records) ? prior : {
        ...cut,
        segments: renderCommandOutput(cut.records, cut.head),
      });
    }
    previous.current = cuts;
    publish(cuts);
  }, [fallback, legacy, live.data, publish]);
  return null;
}

export function CommandOutputFeeds({ runs, publish }) {
  const scopes = [];
  // Fill an existing batch before opening another. Retain the scopes of
  // older cards as newer cards are added, except for the final partial batch.
  const ids = runs.slice(0, OUTPUT_CARD_LIMIT).map((run) => run.session).reverse();
  for (let i = 0; i < ids.length; i += OUTPUT_BATCH) {
    scopes.push(ids.slice(i, i + OUTPUT_BATCH).sort().join(','));
  }
  return scopes.map((scope) => <CommandOutputBatch key={scope} scope={scope} publish={publish} />);
}

// A pre-live-state server has neither raw captured bytes nor a cursor on its
// chunks. Fence the one-time captured read against newer live chunks.
function useLegacyOutput(ids, enabled) {
  const records = useRef(new Map());
  const [cuts, setCuts] = useState(() => new Map());
  useEffect(() => {
    if (!enabled) return;
    const ctl = new AbortController();
    async function load() {
      for (const id of ids) {
        if (ctl.signal.aborted) break;
        const before = records.current.get(id);
        const res = await api('GET', `/api/commands/${encodeURIComponent(id)}`, undefined, { signal: ctl.signal });
        if (ctl.signal.aborted || records.current.get(id) !== before || before?.live || !res.ok) continue;
        const segments = (res.data.output ?? []).slice(-400).map((seg, index) => ({ ...seg, id: `captured-${index}` }));
        const cut = { segments, decoders: new Map(), serial: 0 };
        records.current.set(id, cut);
        setCuts(new Map(records.current));
      }
    }
    load();
    return () => ctl.abort();
  }, [ids, enabled]);

  useEvents((frame) => {
    if (!enabled || !ids.includes(frame?.session)) return;
    const last = records.current.get(frame.session);
    if (frame.type === 'chunk') {
      const decoders = last?.decoders ?? new Map();
      let decoder = decoders.get(frame.stream);
      if (!decoder) {
        decoder = new TextDecoder();
        decoders.set(frame.stream, decoder);
      }
      const text = decoder.decode(outputBytes(frame.data), { stream: true });
      const serial = (last?.serial ?? 0) + 1;
      const segments = last?.segments ?? EMPTY;
      records.current.set(frame.session, {
        live: true, serial, decoders,
        segments: text ? [...segments, { id: serial, stream: frame.stream, text }].slice(-400) : segments,
      });
    } else if (frame.type === 'command' && frame.event === 'exited' && last) {
      const segments = [...last.segments];
      for (const [stream, decoder] of last.decoders) {
        const text = decoder.decode();
        if (text) segments.push({ id: `end-${stream}`, stream, text });
      }
      records.current.set(frame.session, { ...last, segments, decoders: new Map() });
    } else {
      return;
    }
    setCuts(new Map(records.current));
  });
  return cuts;
}

export function visibleCommandOutput(run, cut, limited) {
  if (cut) return cut.segments;
  if (run.output_preview?.length) return renderCommandOutput(run.output_preview);
  return limited ? [outputNote('limit', 'live output subscription limit reached')] : EMPTY;
}
