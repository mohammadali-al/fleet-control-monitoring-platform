import test from 'node:test';
import assert from 'node:assert/strict';
import { renderCommandOutput } from './commandOutput.js';

const record = (start, stream, ...bytes) => ({ start, stream, data: Buffer.from(bytes).toString('base64') });

test('reassembles split UTF-8 at its original stream position', () => {
  const records = [
    record(0, 'stdout', 65, 0xe2),
    record(2, 'stderr', 69),
    record(3, 'stdout', 0x82),
    record(4, 'stdout', 0xac, 90),
  ];
  const head = { available: true, start: 0, next: 6, closed: true };
  const rendered = renderCommandOutput(records, head);
  assert.deepEqual(rendered.map(({ stream, text }) => [stream, text]), [
    ['stdout', 'A€'], ['stderr', 'E'], ['stdout', 'Z'],
  ]);
  assert.equal(renderCommandOutput(records.slice(0, 3)).map((r) => r.text).join(''), 'AE');
  assert.deepEqual(renderCommandOutput(records, head), rendered);
});

test('labels missing byte ranges and preserves an available tail', () => {
  const records = [record(2, 'stdout', 0x82, 0xac, 65), record(7, 'stderr', 69)];
  const rendered = renderCommandOutput(records, { available: true, start: 2, next: 10, closed: true });
  assert.match(rendered[0].text, /bytes 0–1 unavailable/);
  assert.equal(rendered[1].text, 'A');
  assert.match(rendered[2].text, /bytes 5–6 unavailable/);
  assert.equal(rendered[3].text, 'E');
  assert.match(rendered[4].text, /bytes 8–9 unavailable/);
  assert.match(renderCommandOutput([], { available: false })[0].text, /history unavailable/);
});

test('holds a trailing partial code point until an explicit end', () => {
  const records = [record(0, 'stdout', 0xf0, 0x9f)];
  const head = { available: true, start: 0, next: 2 };
  assert.equal(renderCommandOutput(records, head)[0].text, '');
  assert.equal(renderCommandOutput(records, { ...head, closed: true })[0].text, '�');
});
