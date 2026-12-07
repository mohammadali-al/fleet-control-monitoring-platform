import { api } from './api.js';

export const MAX_ITEMS = 8192;
export const MAX_STATE_BYTES = 16 * 1024 * 1024;
export const APPEND_TAIL = 1024;
export const MAX_FRAME_BYTES = 256 * 1024;
const MAX_PAGE_BYTES = 512 * 1024;
const MAX_PAGES = 128;
const encoder = new TextEncoder();
export const rowBytes = (key, value) => encoder.encode(JSON.stringify(value)).byteLength + key.length * 6 + 32;
const safeToken = (value) => typeof value === 'string' && /^[a-zA-Z0-9_-]{1,48}$/.test(value);

export const isRevision = (number) => Number.isSafeInteger(number) && number >= 0;
const isKey = (key) => typeof key === 'string' && key.length > 0 && key.length <= 160;
export const validItems = (items) => Array.isArray(items) && items.length <= MAX_ITEMS &&
  items.every((item) => item && isKey(item.key) && item.value !== undefined);

export const liveAdapters = {
  machines: {
    normalize(params) {
      return params && Object.keys(params).length ? null : '';
    },
    present(rows, meta) {
      const machines = Array.from(rows.values());
      machines.sort((a, b) => Number(!!a.removed) - Number(!!b.removed) ||
        (a.id < b.id ? -1 : Number(a.id > b.id)));
      return { ...meta, machines };
    },
    legacy: {
      url: () => '/api/machines',
      snapshot(data) {
        if (!Array.isArray(data.machines) || data.machines.length > MAX_ITEMS ||
            data.machines.some((row) => !isKey(row?.id))) return null;
        const { machines, ...meta } = data;
        return { rows: new Map(machines.map((row) => [row.id, row])), meta };
      },
      event(frame) {
        if (frame?.type === 'machine' && isKey(frame.machine?.id)) {
          return { key: frame.machine.id, value: frame.machine };
        }
        if (frame?.type === 'machine_removed' && isKey(frame.on)) {
          return { key: frame.on };
        }
        return null;
      },
    },
  },
};

export function describeLiveKey(stream, params, adapters = liveAdapters) {
  // Require the actual end of input; JS's $ also matches before a final newline.
  if (typeof stream !== 'string' || stream.length > 48 || !/^[\w-]+(?:\.[\w-]+)*(?![\s\S])/.test(stream)) return null;
  const adapter = Object.prototype.hasOwnProperty.call(adapters, stream) ? adapters[stream] : null;
  const scope = adapter?.normalize
    ? adapter.normalize(params)
    : (params && Object.keys(params).some((key) => key !== 'scope') ? null : (params?.scope ?? ''));
  if (typeof scope !== 'string' || encoder.encode(scope).length > 160) return null;
  return { stream, scope, adapter, key: JSON.stringify([stream, scope]) };
}

export const requestLive = (url, options) => api('GET', url, undefined, { ...options, live: true });

export async function readLiveSnapshot(request, entry, task) {
  const query = new URLSearchParams();
  const headers = {};
  if (entry.scope) {
    if (entry.adapter?.scopeHeader) headers[entry.adapter.scopeHeader] = entry.scope;
    else query.set('scope', entry.scope);
  }
  if (task.after) query.set('after', task.after);
  const url = `/api/live/${encodeURIComponent(entry.stream)}`;
  const options = { signal: task.controller.signal, etag: task.etag, maxBytes: MAX_PAGE_BYTES };
  if (Object.keys(headers).length) options.headers = headers;
  let first = null;
  let pageToken;
  let itemBytes = 0;
  let lastKey;
  const items = new Map();

  for (let pageNum = 0; pageNum < MAX_PAGES; pageNum++) {
    const qs = query.toString();
    const reply = await request(qs ? `${url}?${qs}` : url, options);
    if (options.signal.aborted) return null;
    if (task.session && reply.session && reply.session !== task.session) return { error: 'session_changed' };
    if (!reply.ok) {
      if (reply.status === 304 && task.session && reply.session !== task.session) return { error: 'invalid_snapshot' };
      return { status: reply.status, error: reply.data?.error, session: reply.session };
    }
    const page = reply.data;
    const length = reply.bytes ?? JSON.stringify(page).length;
    if ((task.session && task.session !== reply.session) || !isRevision(page?.revision) ||
        !safeToken(page.epoch) || !validItems(page.items) ||
        (page.after ?? '') !== task.after || (page.cursor !== undefined && !isKey(page.cursor)) ||
        length > MAX_PAGE_BYTES) {
      return { error: 'invalid_snapshot' };
    }
    if (first === null) {
      first = { ...page, etag: reply.etag, session: reply.session };
    } else if (page.epoch !== first.epoch || page.revision !== first.revision ||
               page.cursor !== first.cursor || reply.etag !== first.etag || reply.session !== first.session) {
      return { error: 'snapshot_expired' };
    }
    for (const { key, value } of page.items) {
      if (items.has(key)) return { error: 'invalid_snapshot' };
      itemBytes += rowBytes(key, value);
      items.set(key, value);
      lastKey = key;
    }
    if (items.size > MAX_ITEMS || itemBytes > MAX_STATE_BYTES) return { error: 'invalid_snapshot' };
    if (page.next === undefined) {
      if (entry.kind === 'append' && items.size && lastKey !== page.cursor) {
        return { error: 'invalid_snapshot' };
      }
      return { ...first, items, status: 200 };
    }
    if (!safeToken(page.page) || !page.items.length ||
        (pageToken && pageToken !== page.page) || page.next !== items.size) {
      return { error: 'invalid_snapshot' };
    }
    pageToken = page.page;
    query.delete('after');
    query.set('page', pageToken);
    query.set('offset', page.next);
    options.etag = undefined;
  }
  return { error: 'snapshot_page_limit' };
}
