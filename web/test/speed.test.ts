import assert from 'node:assert/strict';
import { test } from 'node:test';
import { limitText, limitWords, MAX_KIB, readLimit } from '../src/lib/speed.ts';

test('MB/s becomes KiB/s', () => {
  assert.deepEqual(readLimit('1'), { kib: 977, error: '' });
  assert.equal(readLimit('10').kib, 9766);
  assert.equal(readLimit('2.5').kib, 2441);
  assert.equal(readLimit(' 2,5 ').kib, 2441);
  assert.equal(readLimit('2147').kib <= MAX_KIB, true);
});

test('empty and 0 mean no limit', () => {
  for (const t of ['', '  ', '0', '0.0']) assert.deepEqual(readLimit(t, 500), { kib: 0, error: '' }, t);
  assert.equal(limitText(0), '');
  assert.equal(limitWords(0), '');
});

test('what is typed comes back the same', () => {
  for (const t of ['0.1', '0.2', '1', '2.5', '10', '99.9', '1250', '2147']) assert.equal(limitText(readLimit(t).kib), t);
});

test('a stored limit is never changed by only looking at it', () => {
  for (let kib = 0; kib <= 20_000; kib++) assert.equal(readLimit(limitText(kib), kib).kib, kib);
  // Small ones also come back when typed again.
  for (let kib = 1; kib < 98; kib++) assert.equal(readLimit(limitText(kib)).kib, kib);
});

test('a small limit never turns into no limit', () => {
  assert.equal(limitText(1), '0.001');
  assert.equal(limitWords(1), 'limit 0.001 MB/s');
  assert.equal(readLimit('0.001').kib, 1);
});

test('other text is refused, not read as no limit', () => {
  for (const t of ['abc', '-1', '1e3', '1.000', '1,000', '1.2.3', '5 MB', '0x10', 'Infinity']) assert.match(readLimit(t).error, /Type a number/, t);
  assert.match(readLimit('2148').error, /highest/);
  assert.match(readLimit('99999').error, /highest limit is 2147 MB\/s/);
});

test('the limit has words', () => assert.equal(limitWords(9766), 'limit 10 MB/s'));
