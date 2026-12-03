// Draws single parts of the page the way Vite builds them, without a browser.
import assert from 'node:assert/strict';
import { after, before, test } from 'node:test';
import { createServer, type ViteDevServer } from 'vite';

let vite: ViteDevServer;
let render: (c: any, o: { props: any }) => { body: string };

before(async () => {
  // The parts look at the address bar when they are loaded.
  Object.assign(globalThis, { location: { hash: '' }, window: { addEventListener() {} } });
  vite = await createServer({ root: new URL('..', import.meta.url).pathname, logLevel: 'error', appType: 'custom', server: { middlewareMode: true, hmr: false, ws: false, watch: null }, optimizeDeps: { noDiscovery: true } });
  ({ render } = (await vite.ssrLoadModule('svelte/server')) as any);
});
after(() => vite.close());

async function draw(file: string, props: any): Promise<string> {
  return render((await vite.ssrLoadModule(`/src/${file}.svelte`)).default, { props }).body.replace(/<!--.*?-->/g, '');
}

const entry = (phase: string, limits = { down_kib: 0, up_kib: 0 }) => ({
  silo: { slug: 'a', name: 'Tracker A', domains: ['tracker-a.example'], web: { kind: 'vpn' }, rules: {}, indexers: [], limits },
  state: { slug: 'a', phase, reason: '', parts: {}, port: 1, checks: [], plug_test: { at: new Date().toISOString(), ok: true, details: [] }, down_speed: 8e6, up_speed: 0, ratio: 1, torrents: 1, free_space: {} },
});

test('a silo card shows a limit only if there is one', async () => {
  const none = await draw('pages/SiloCard', { e: entry('running') });
  assert.doesNotMatch(none, /limit/);
  const one = await draw('pages/SiloCard', { e: entry('running', { down_kib: 9766, up_kib: 0 }) });
  assert.equal(one.match(/limit 10 MB\/s/g)?.length, 1);
});

const status = { auto: true, ready: true, problem: '', page_user: 'tim', page_pass: 'the-page-password', own_login: true };
const card = (p: any) => draw('pages/ProwlarrCard', { p, badUrl: () => '', onchange() {}, onother() {} });

test('Prowlarr’s login is shown only if TIM made it, and hidden at first', async () => {
  const own = await card(status);
  assert.match(own, /Ready/);
  assert.match(own, /Copy Password/);
  assert.doesNotMatch(own, /the-page-password/);
  const theirs = await card({ ...status, own_login: false });
  assert.doesNotMatch(theirs, /Copy Password|the-page-password/);
  assert.match(theirs, /TIM does not know it/);
});

test('the address and key of Prowlarr are hidden when TIM sets it up', async () => {
  assert.doesNotMatch(await card(status), /API key/);
});

test('a problem with Prowlarr is shown', async () => {
  const html = await card({ ...status, ready: false, problem: 'The key file is missing.', own_login: false, page_pass: '' });
  assert.match(html, /The key file is missing\./);
  assert.match(html, /Not ready/);
});

const manual = (p: any) => draw('pages/ManualProwlarr', { prow: { url: p.saved, key: '', has_key: !!p.saved, auto: false, ...p }, badUrl: () => '' });

test('nobody is told to empty Prowlarr’s address if TIM can not find its own Prowlarr', async () => {
  // An old compose.yml: TIM's own Prowlarr, but filled in by hand.
  const old = await manual({ saved: 'http://prowlarr:9696', can_auto: false });
  assert.doesNotMatch(old, /Leave empty to use/);
  assert.match(old, /Don’t empty this/);
  assert.match(old, /update compose\.yml/);
  const gone = await manual({ saved: '', can_auto: false });
  assert.doesNotMatch(gone, /Leave empty to use|Don’t empty/);
  assert.match(gone, /update compose\.yml/);
});

test('from another Prowlarr there is a way back to TIM’s own one', async () => {
  const other = await manual({ saved: 'http://mine:9696', can_auto: true });
  assert.match(other, /Leave empty to use the Prowlarr that comes with TIM\./);
  assert.doesNotMatch(other, /compose\.yml/);
});

const tracker = { id: 1, name: 'Tracker A', slug: 'a', definition: 'a', url: 'https://tracker-a.example/', enabled: false, problem: '', waiting: false };
const row = (t: any, e?: any) => draw('silo/TrackerRow', { t, e, onchange() {} });
const button = (html: string, name: string) => html.match(new RegExp(`<button[^>]*aria-label="${name}"[^>]*>`))?.[0] ?? '';

test('a tracker can be turned on and tested only while its silo runs', async () => {
  for (const [phase, off] of [['running', false], ['stopped', true], ['blocked', true], ['checking', true]] as [string, boolean][]) {
    const html = await row(tracker, entry(phase));
    for (const b of ['Turn on Tracker A', 'Test Tracker A']) {
      assert.notEqual(button(html, b), '', b);
      assert.equal(/ disabled/.test(button(html, b)), off, `${b}, ${phase}`);
    }
    assert.doesNotMatch(button(html, 'Remove Tracker A'), / disabled/);
  }
});

test('a tracker can always be turned off', async () => {
  const b = button(await row({ ...tracker, enabled: true }, entry('blocked')), 'Turn off Tracker A');
  assert.notEqual(b, '');
  assert.doesNotMatch(b, / disabled/);
});

test('a tracker that waits for its silo says so, and can be kept off', async () => {
  for (const phase of ['stopped', 'blocked', 'running']) {
    const html = await row({ ...tracker, waiting: true }, entry(phase));
    assert.match(html, /Waiting/);
    assert.match(html, /TIM turns it on when the silo runs\./);
    const b = button(html, 'Keep Tracker A off');
    assert.notEqual(b, '', phase);
    assert.doesNotMatch(b, / disabled/);
  }
  for (const t of [tracker, { ...tracker, enabled: true }]) {
    const html = await row(t, entry('stopped'));
    assert.doesNotMatch(html, /Keep it off|Waiting|turns it on when/);
  }
});

test('a tracker without a silo has no buttons, and says what is wrong', async () => {
  const html = await row({ ...tracker, slug: '', problem: 'It belongs to no silo.' });
  assert.doesNotMatch(html, /<button/);
  assert.match(html, /It belongs to no silo\./);
});

const field = { name: 'x', label: 'Thing', help: '', type: 'text', advanced: false, secret: false, value: null, options: [] };
const box = (f: any, value: unknown = '', error = '') => draw('forms/FieldBox', { f: { ...field, ...f }, value, error });

test('a secret is a hidden, empty box that the browser does not save', async () => {
  for (const f of [{ type: 'password' }, { type: 'text', secret: true, value: 'old-secret' }]) {
    const html = await box(f);
    assert.match(html, /<input[^>]*type="password"/);
    assert.match(html, /autocomplete="off"/);
    assert.doesNotMatch(html, /old-secret/);
  }
  assert.doesNotMatch(await box({}), /type="password"/);
});

test('Prowlarr’s texts can not put anything into the page', async () => {
  const bad = '<img src="https://elsewhere.example/x" onerror="alert(1)"><script>alert(1)</script><a href="https://elsewhere.example/">more</a>';
  for (const type of ['info', 'text', 'password', 'checkbox', 'select', 'number']) {
    const html = await box({ type, label: bad, help: bad, value: type === 'info' ? bad : null, options: [{ value: 1, name: bad }] });
    assert.doesNotMatch(html, /<(img|script|a)\b/, type);
  }
});

test('a mistake is shown at its box', async () => assert.match(await box({ type: 'number' }, 'many', 'Type a number.'), /aria-invalid="true"[\s\S]*Type a number\./));

test('a finding reads as a sentence', async () => {
  const html = await draw('ui/Findings', { findings: [{ level: 'warn', where: 'Sonarr', text: 'Not tied.', fix: false }] });
  assert.match(html.replace(/<[^>]*>/g, ''), /Sonarr: Not tied\./);
});
