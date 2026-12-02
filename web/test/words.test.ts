import assert from 'node:assert/strict';
import { test } from 'node:test';
import { qr } from '../src/lib/qr.ts';
import { reminders, summary, torrentWords } from '../src/lib/words.ts';

const NOW = Date.parse('2026-01-10T12:00:00Z');
const DAY = 86400_000;
const at = (days: number) => new Date(NOW + days * DAY).toISOString();

function entry(rules = {}, state = {}, web = { kind: 'vpn', proxy_url: '', via_vpn: false }): any {
  return {
    silo: { slug: 'a', name: 'A', web, rules: { vpn_allowed: 'yes', web_vpn_allowed: 'yes', login_every_days: 0, last_login: null, proxy_expires: null, ...rules } },
    state: { phase: 'running', port: 1, plug_test: { at: at(-1), ok: true, details: [] }, ...state },
  };
}
const texts = (e: any) => reminders(e, NOW).map((r) => r.text);

test('a healthy silo has no reminders', () => assert.deepEqual(texts(entry()), []));

test('reminders', () => {
  assert.deepEqual(texts(entry({}, { plug_test: null })), ['Plug test never run']);
  assert.deepEqual(texts(entry({ login_every_days: 30, last_login: at(-27) })), ['Login due in 3 days']);
  assert.deepEqual(texts(entry({ login_every_days: 30, last_login: at(-32) })), ['Login is 2 days late']);
  assert.deepEqual(texts(entry({ login_every_days: 30, last_login: at(-5) })), []);
  const proxy = { kind: 'proxy', proxy_url: '', via_vpn: true };
  assert.deepEqual(texts(entry({ proxy_expires: at(9) }, {}, proxy)), ['Proxy rental ends in 9 days']);
  assert.match(texts(entry({ web_vpn_allowed: 'no' }))[0], /forbids VPNs on its website/);
  assert.match(texts(entry({}, { port: 0 }))[0], /No open port/);
});

test('the sentence on the dashboard', () => {
  const p = (...phases: string[]) => summary(phases.map((phase) => ({ state: { phase } }) as any)).text;
  assert.equal(p(), 'No silos yet');
  assert.equal(p('running', 'running'), 'All 2 silos are running and sealed');
  assert.equal(p('running', 'blocked', 'stopped'), '1 blocked, 1 running, 1 stopped');
});

test('torrent states have words', () => {
  assert.equal(torrentWords('stoppedUP').word, 'Paused, finished');
  assert.equal(torrentWords('metaDL').word, 'Waiting for data');
  assert.equal(torrentWords('checkingResumeData').word, 'Checking files');
});

test('QR codes have the right size and corner marks', () => {
  for (const [text, size] of [['hello', 21], ['x'.repeat(100), 41], ['x'.repeat(200), 57]] as [string, number][]) {
    const m = qr(text);
    assert.equal(m.length, size);
    for (const [x, y] of [[0, 0], [size - 7, 0], [0, size - 7]]) {
      assert.ok(m[y].slice(x, x + 7).every(Boolean) && !m[y + 1][x + 1] && m[y + 3][x + 3]);
    }
  }
  assert.throws(() => qr('x'.repeat(5000)));
});
