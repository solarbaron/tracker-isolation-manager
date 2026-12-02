import assert from 'node:assert/strict';
import { test } from 'node:test';
import * as f from '../src/lib/format.ts';

test('bytes and speed', () => {
  assert.equal(f.bytes(0), '0 B');
  assert.equal(f.bytes(999), '999 B');
  assert.equal(f.bytes(1000), '1.0 KB');
  assert.equal(f.bytes(1_536_000), '1.5 MB');
  assert.equal(f.bytes(250e9), '250 GB');
  assert.equal(f.bytes(999_960), '1.0 MB');
  assert.equal(f.bytes(NaN), '0 B');
  assert.equal(f.speed(2.4e6), '2.4 MB/s');
});

test('ratio and percent', () => {
  assert.equal(f.ratio(1), '1.00');
  assert.equal(f.ratio(-1), '∞');
  assert.equal(f.percent(0.9999), '99.9%');
  assert.equal(f.percent(1), '100%');
});

test('time', () => {
  const now = Date.parse('2026-01-10T12:00:00Z');
  assert.equal(f.ago('0001-01-01T00:00:00Z', now), 'never');
  assert.equal(f.ago(null, now), 'never');
  assert.equal(f.ago('2026-01-10T11:59:50Z', now), 'just now');
  assert.equal(f.ago('2026-01-10T11:55:00Z', now), '5 minutes ago');
  assert.equal(f.ago('2026-01-07T12:00:00Z', now), '3 days ago');
  assert.equal(f.ago('2026-01-13T12:00:00Z', now), 'in 3 days');
  assert.equal(f.duration(1), '1 second');
  assert.equal(f.daysUntil('2026-01-12T12:00:00Z', now), 2);
  assert.equal(f.daysUntil(null, now), null);
});

test('a date survives going through a date box', () => {
  assert.equal(f.toDateInput(f.fromDateInput('2026-03-29')), '2026-03-29');
  assert.equal(f.fromDateInput(''), null);
  assert.equal(f.toDateInput('0001-01-01T00:00:00Z'), '');
});

test('slugify gives names the server accepts', () => {
  for (const [name, want] of [['Tracker A', 'tracker-a'], ['  Ünïcode!! 2 ', 'unicode-2'], ['123 Go', 'go'], ['a', ''], ['x'.repeat(40), 'x'.repeat(30)]]) {
    assert.equal(f.slugify(name), want);
    if (want) assert.ok(f.validSlug(want));
  }
  assert.ok(!f.validSlug('bad-'));
});

test('domains', () => {
  assert.deepEqual(f.splitDomains('https://www.Tracker-A.example/login, *.tracker-b.example:443  tracker-a.example'), ['tracker-a.example', 'tracker-b.example']);
  assert.ok(f.validDomain('a-b.example'));
  for (const d of ['localhost', '-a.example', 'a..example', '203.0.113.5']) assert.ok(!f.validDomain(d), d);
  assert.equal(f.domainOverlap(['tracker.example'], ['x.tracker.example']), 'x.tracker.example');
  assert.equal(f.domainOverlap(['tracker.example'], ['mytracker.example']), null);
});
