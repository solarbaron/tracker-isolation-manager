import assert from 'node:assert/strict';
import { test } from 'node:test';
import { api, ApiError } from '../src/lib/api.ts';

interface Sent {
  method: string;
  url: string;
  body: unknown;
  tim: string | undefined;
}

/** Answers the next calls and remembers what was asked. */
function server(answer: unknown, status = 200): Sent[] {
  const sent: Sent[] = [];
  globalThis.fetch = (async (url: string, o: RequestInit) => {
    sent.push({ method: o.method ?? '', url, body: o.body ? JSON.parse(String(o.body)) : undefined, tim: (o.headers as Record<string, string>)['X-TIM'] });
    return new Response(JSON.stringify(answer), { status });
  }) as typeof fetch;
  return sent;
}

test('an old server without limits means no limits', async () => {
  server({ silo: { spec: { slug: 'a' } } });
  assert.deepEqual((await api.silo('a')).silo.limits, { down_kib: 0, up_kib: 0 });
  server({ silo: { slug: 'a', limits: { down_kib: 5, up_kib: 7 } } });
  assert.deepEqual((await api.silo('a')).silo.limits, { down_kib: 5, up_kib: 7 });
});

test('a change of only the limits sends only the limits', async () => {
  const sent = server({ silo: { slug: 'a' } });
  await api.updateSilo('a', { limits: { down_kib: 5, up_kib: 0 } });
  assert.deepEqual(sent, [{ method: 'PUT', url: '/api/silos/a', body: { limits: { down_kib: 5, up_kib: 0 } }, tim: '1' }]);
});

test('tracker calls go to the right place', async () => {
  let sent = server({ tracker: { id: 4, name: 'X' }, findings: null, enabled: false, note: 'later' });
  const r = await api.addTracker('a', { definition: 'x', name: 'X', url: 'https://x.example/', fields: { username: 'me' } });
  assert.deepEqual(r, { tracker: { id: 4, name: 'X', slug: '', definition: '', url: '', enabled: false, problem: '', waiting: false }, findings: [], enabled: false, note: 'later' });
  assert.deepEqual(sent[0], { method: 'POST', url: '/api/silos/a/trackers', body: { definition: 'x', name: 'X', url: 'https://x.example/', fields: { username: 'me' } }, tim: '1' });

  sent = server({});
  await api.trackerAct('a', 4, 'disable');
  await api.removeTracker('a', 4);
  await api.definition('odd/../id?x').catch(() => {});
  assert.deepEqual(sent.map((s) => `${s.method} ${s.url} ${s.tim}`), ['POST /api/silos/a/trackers/4/disable 1', 'DELETE /api/silos/a/trackers/4 1', 'GET /api/trackers/definitions/odd%2F..%2Fid%3Fx undefined']);
});

test('odd answers do not break the page', async () => {
  server({ definitions: [{ id: 'a', urls: ['https://a.example/', 'https://a.example/', 5, ''] }, { id: 'a' }, { id: 'b', name: 'B', urls: null }] });
  const d = await api.definitions();
  assert.deepEqual(d.map((x) => [x.id, x.name, x.urls]), [['a', 'a', ['https://a.example/']], ['b', 'B', []]]);
  server({ definition: { id: 'a' }, fields: [{ name: 'sort', options: [{ value: 3 }] }, { name: 'user', options: null }] });
  const { fields } = await api.definition('a');
  assert.deepEqual(fields.map((f) => [f.label, f.type, f.value, f.options]), [['sort', '', null, [{ value: 3, name: '3' }]], ['user', '', null, []]]);
  server({ trackers: null });
  assert.deepEqual(await api.trackers(), []);
  server({ trackers: [{ id: 1, waiting: true }, { id: 2 }, { id: 3, waiting: true, enabled: true }] });
  assert.deepEqual((await api.trackers()).map((t) => t.waiting), [true, false, false]);
  server({});
  assert.deepEqual(await api.prowlarr(), { auto: false, ready: false, problem: '', page_user: '', page_pass: '', own_login: false });
  server({ apps: null });
  assert.deepEqual(await api.arr(), { prowlarr: { url: '', has_key: false, auto: false, can_auto: false }, apps: [] });
  server({ prowlarr: { url: 'http://mine:9696', has_key: true, auto: false, can_auto: true } });
  assert.deepEqual((await api.arr()).prowlarr, { url: 'http://mine:9696', has_key: true, auto: false, can_auto: true });
});

test('the server’s reason is shown', async () => {
  server({ error: 'The address does not belong to this silo.' }, 400);
  await assert.rejects(api.addTracker('a', { definition: 'x', name: 'X', url: 'x', fields: {} }), (e: ApiError) => e.status === 400 && e.message === 'The address does not belong to this silo.');
});
