/**
 * Strict JSON API helper matching the panel backend contract.
 * Returns `{ ok, status, data }` without throwing on HTTP/network errors.
 */
export async function api(method, url, body, options = {}) {
  const { signal, etag, live = false, maxBytes, headers: extraHeaders } = options;
  const headers = { ...(extraHeaders || {}), Accept: 'application/json' };
  const opts = { method, headers, credentials: 'same-origin', signal };
  if (etag) headers['If-None-Match'] = etag;
  if (live) opts.cache = 'no-store';
  if (body !== undefined) {
    headers['Content-Type'] = 'application/json';
    opts.body = JSON.stringify(body);
  }
  try {
    const resp = await fetch(url, opts);
    const txt = maxBytes ? await readBounded(resp, maxBytes) : await resp.text();
    let data = {};
    if (txt) {
      try {
        data = JSON.parse(txt);
      } catch {
        data = { error: txt || resp.statusText };
      }
    }
    const result = { ok: resp.ok, status: resp.status, data: data || {} };
    if (live) {
      result.etag = resp.headers.get('ETag');
      result.session = resp.headers.get('X-Live-Session');
      result.bytes = txt.length;
    }
    return result;
  } catch (err) {
    return {
      ok: false,
      status: 0,
      data: { error: `Cannot reach the main server: ${err.message}` },
    };
  }
}

async function readBounded(response, maxBytes) {
  if (!response.body) return '';
  const reader = response.body.getReader();
  const decoder = new TextDecoder();
  let total = 0;
  let text = '';
  try {
    for (;;) {
      const { done, value } = await reader.read();
      if (done) return text + decoder.decode();
      total += value.byteLength;
      if (total > maxBytes) {
        await reader.cancel();
        throw new Error('Response exceeds the live state size limit');
      }
      text += decoder.decode(value, { stream: true });
    }
  } finally {
    reader.releaseLock();
  }
}
