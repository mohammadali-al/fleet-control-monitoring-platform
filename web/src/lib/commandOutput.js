const decoder = new TextDecoder('utf-8', { ignoreBOM: true });

export function outputBytes(encoded) {
  return Uint8Array.from(atob(encoded), (char) => char.charCodeAt(0));
}

function utf8Width(byte) {
  if (byte >= 0xc2 && byte <= 0xdf) return 2;
  if (byte >= 0xe0 && byte <= 0xef) return 3;
  if (byte >= 0xf0 && byte <= 0xf4) return 4;
  return 1;
}

function continuation(byte) {
  return (byte & 0xc0) === 0x80;
}

function incompleteStart(bytes) {
  let index = bytes.length - 1;
  while (index >= 0 && bytes.length - index <= 3 && continuation(bytes[index])) index--;
  return index >= 0 && utf8Width(bytes[index]) > bytes.length - index ? index : bytes.length;
}

export const outputNote = (id, text) => ({ id, stream: 'note', text: `[${text}]\n` });

// Records retain one cursor across stdout and stderr. A code point split by
// another stream occupies the same position as its first byte, even though
// the last byte arrived later.
export function renderCommandOutput(records, head) {
  const segments = [];
  if (head && !head.available) return [outputNote('unavailable', 'output history unavailable')];
  let expected = head?.start ?? records[0]?.start ?? 0;
  let gap = expected > 0;
  if (gap) segments.push(outputNote('truncated', `output truncated, bytes 0–${expected - 1} unavailable`));
  const pending = new Map();
  const started = new Set();

  for (const record of records) {
    if (record.start !== expected) {
      segments.push(outputNote(`gap-${expected}`, `output bytes ${expected}–${record.start - 1} unavailable`));
      pending.clear();
      started.clear();
      gap = true;
    }
    const { stream, start } = record;
    let bytes = outputBytes(record.data);
    expected = start + bytes.length;
    const previous = pending.get(stream);
    if (previous) {
      let count = 0;
      while (count < bytes.length && count < previous.need && continuation(bytes[count])) count++;
      const joined = new Uint8Array(previous.bytes.length + count);
      joined.set(previous.bytes);
      joined.set(bytes.subarray(0, count), previous.bytes.length);
      if (count < previous.need && count === bytes.length) {
        previous.bytes = joined;
        previous.need -= count;
        continue;
      }
      previous.segment.text += decoder.decode(joined);
      pending.delete(stream);
      bytes = bytes.subarray(count);
    } else if (gap && !started.has(stream)) {
      let skip = 0;
      while (skip < bytes.length && continuation(bytes[skip])) skip++;
      bytes = bytes.subarray(skip);
    }
    started.add(stream);
    if (!bytes.length) continue;
    const end = incompleteStart(bytes);
    const segment = { id: start, stream, text: decoder.decode(bytes.subarray(0, end)) };
    segments.push(segment);
    if (end < bytes.length) {
      pending.set(stream, { segment, bytes: bytes.subarray(end), need: utf8Width(bytes[end]) - (bytes.length - end) });
    }
  }
  if (head && expected < head.next) {
    segments.push(outputNote('missing-tail', `output bytes ${expected}–${head.next - 1} unavailable`));
  } else if (head?.closed) {
    for (const fragment of pending.values()) fragment.segment.text += decoder.decode(fragment.bytes);
  }
  return segments;
}
