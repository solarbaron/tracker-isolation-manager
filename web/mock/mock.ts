// A pretend controller, only for `npm run dev` and `npm run preview`. It is never
// part of the build. Everything in it is made up.
//   TIM_MOCK=setup | login | 2fa   start at that screen (default: logged in)
//   TIM_MOCK=empty                 no silos yet
//   TIM_MOCK=manual                a Prowlarr that the person set up
//   TIM_MOCK=noprowlarr            TIM's own Prowlarr does not work
// Password "demo-password", 2FA code 123456.
import type { IncomingMessage, ServerResponse } from 'node:http';
import type { Plugin } from 'vite';

// The same as pageCSP in internal/api/security.go.
const CSP =
  "default-src 'none'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; font-src 'self' data:; connect-src 'self'; frame-src 'self'; manifest-src 'self'; form-action 'self'; base-uri 'none'; object-src 'none'; frame-ancestors 'none'";

const now = () => new Date().toISOString();
const past = (days: number) => new Date(Date.now() - days * 86400_000).toISOString();
const future = (days: number) => past(-days);

type Any = any;

function silo(slug: string, name: string, domain: string, over: Any = {}): Any {
  return {
    spec: {
      slug, domains: [domain], gate_key: '', ctrl_key: '', qbit_user: 'tim', qbit_pass: '',
      vpn: { VPN_TYPE: 'wireguard', VPN_SERVICE_PROVIDER: 'protonvpn', WIREGUARD_PRIVATE_KEY: '', WIREGUARD_ADDRESSES: '10.2.0.2/32', SERVER_COUNTRIES: 'Switzerland', VPN_PORT_FORWARDING: 'on', PORT_FORWARD_ONLY: 'on' },
      web: { kind: 'vpn' }, timezone: 'Europe/Zurich', lang: 'en_GB.UTF-8', storage: ['video'], ...over.spec,
    },
    name, enabled: true, arr_pass: '', proxy_pass: '', indexers: over.indexers ?? [], has_vpn: { WIREGUARD_PRIVATE_KEY: true, ...over.has_vpn }, has_proxy_url: !!over.has_proxy_url,
    rules: { vpn_allowed: 'yes', web_vpn_allowed: 'yes', cross_seed_allowed: 'yes', min_seed_hours: 72, min_ratio: 1, login_every_days: 90, last_login: past(12), proxy_expires: null, allowed_clients: 'qBittorrent 5.x', notes: '', ...over.rules },
    cross: { share: true, receive: false, link_type: 'hardlink', match: 'strict', delay_secs: 60, limit: 50, library: null, api_key: '', ...over.cross },
    limits: over.limits ?? { down_kib: 0, up_kib: 0 }, created_at: past(40), pinned_web_ip: over.pinned ?? '',
  };
}

function checks(over: Any = {}): Any[] {
  return ['torrent_ip', 'web_ip', 'not_home', 'unique_ip', 'pinned_ip', 'settings'].map((name) => ({ name, ok: true, detail: '', at: now(), ...over[name] }));
}

const part = (state: string, days = 2) => ({ state, ...(state === 'running' ? { since: past(days) } : {}) });
const allOn = () => ({ vpn: part('running'), gate: part('running'), qbit: part('running'), browser: part('missing'), cross: part('exited') });
const allOff = () => ({ vpn: part('exited'), gate: part('exited'), qbit: part('exited'), browser: part('missing'), cross: part('missing') });

function state(slug: string, over: Any = {}): Any {
  return { slug, phase: 'stopped', reason: '', parts: allOff(), torrent_ip: '', web_ip: '', port: 0, checks: null, plug_test: null, torrents: 0, down_speed: 0, up_speed: 0, ratio: 0, free_space: { video: 1.02e12 }, ...over };
}

const plug = (ok = true) => ({
  at: past(9), ok,
  details: [
    { name: 'probe_tunnel_up', ok, detail: ok ? 'Nothing gets around the tunnel (14 ways tried).' : 'A name lookup got out.', at: past(9) },
    { name: 'probe_browser', ok: true, detail: 'The browser has no way out of its own.', at: past(9) },
    { name: 'vpn_stopped', ok: true, detail: 'The VPN was stopped.', at: past(9) },
    { name: 'probe_tunnel_down', ok: true, detail: 'Nothing gets out with the VPN off.', at: past(9) },
    { name: 'vpn_restarted', ok: true, detail: 'The VPN is back.', at: past(9) },
  ],
});

function torrents(n: number): Any[] {
  const states = ['stalledUP', 'uploading', 'downloading', 'stalledUP', 'stoppedUP', 'stalledDL', 'stalledUP', 'checkingUP', 'missingFiles'];
  return Array.from({ length: n }, (_, i) => {
    const st = states[i % states.length];
    const done = !/DL|downloading/.test(st);
    return {
      hash: (i + 1).toString(16).padStart(40, '0'), name: `Example.Open.Film.${i + 1}.1080p.${i % 4 === 0 ? 'With.A.Very.Long.Name.That.Does.Not.Want.To.End.' : ''}WEB.x264-DEMO`,
      size: 1.3e9 * ((i % 7) + 1), progress: done ? 1 : 0.1 + (i % 8) / 10, state: st, ratio: (i % 11) / 3, up_speed: st === 'uploading' ? 2.4e6 : 0,
      down_speed: st === 'downloading' ? 8.1e6 : 0, category: ['films', 'series', ''][i % 3], added_on: Math.floor(Date.now() / 1000) - i * 43_000,
      seed_time: done ? i * 40_000 : 0, save_path: '/srv/video/silos/tracker-a', owes_seed: done && i < 6,
    };
  });
}

// ---- kinds of trackers Prowlarr "knows" ----

const field = (name: string, label: string, type: string, over: Any = {}) => ({ name, label, help: '', type, advanced: false, secret: type === 'password', value: null, options: null, ...over });

const DEFS: Any[] = [
  ...['A', 'B', 'C', 'D', 'E'].map((x) => ({
    id: `tracker-${x.toLowerCase()}`, name: `Tracker ${x}`, privacy: 'private', language: 'en-GB', description: `Tracker ${x} is a made-up private tracker for films and series`,
    urls: [`https://tracker-${x.toLowerCase()}.example/`, `https://tracker-${x.toLowerCase()}-mirror.example/`, `http://tracker-${x.toLowerCase()}.example/`],
  })),
  { id: 'tracker-a-api', name: 'Tracker A (API)', privacy: 'private', language: 'en-US', description: 'The same made-up tracker, with a key instead of a password', urls: ['https://api.tracker-a.example/'] },
  { id: 'generic', name: 'Generic Torznab', privacy: 'semiPrivate', language: '', description: 'Any made-up tracker that speaks Torznab', urls: [] },
  ...Array.from({ length: 60 }, (_, i) => ({ id: `demo-${i + 1}`, name: `Demo Tracker ${i + 1}`, privacy: i % 3 ? 'private' : 'semiPrivate', language: ['en-US', 'de-DE', 'fr-FR'][i % 3], description: 'Made up', urls: [`https://demo-${i + 1}.example/`] })),
];

const FIELDS: Any[] = [
  field('baseUrl', 'Base Url', 'select', { value: 'https://tracker-a.example/', options: [{ value: 'https://tracker-a.example/', name: 'https://tracker-a.example/' }] }),
  field('username', 'Username', 'text'),
  field('password', 'Password', 'password', { help: 'The password of your account' }),
  field('cookie', 'Cookie', 'text', { secret: true, value: 'never-show-this', help: 'Use &quot;Copy as cURL&quot;. <a href="https://elsewhere.example/">More</a>' }),
  field('2facode', '2FA code', 'text', { secret: true }),
  field('freeleech', 'Search freeleech only', 'checkbox', { value: false, help: 'Shows freeleech torrents only' }),
  field('sort', 'Sort requested from site', 'select', { value: 4, options: [{ value: 4, name: 'created' }, { value: 5, name: 'size' }, { value: 'seeders', name: 'seeders' }] }),
  field('info_tip', 'About your account', 'info', { value: '<ol><li>Log in with this silo’s browser.</li><li>Turn on <b>RSS keys</b> in your profile.</li></ol>' }),
  field('queryLimit', 'Query Limit', 'number', { advanced: true, help: 'The number of max queries as specified by the respective unit that Prowlarr will allow to the site' }),
  field('seedRatio', 'Seed Ratio', 'number', { advanced: true, value: 1.5 }),
  field('preferMagnet', 'Prefer Magnet URL', 'checkbox', { advanced: true, value: true }),
  field('odd', 'Something new', 'tagSelect', { value: [1] }),
];

export function mockApi(): Plugin {
  const mode = process.env.TIM_MOCK ?? '';
  let setUp = mode !== 'setup';
  let loggedIn = mode !== 'setup' && mode !== 'login' && mode !== '2fa';
  let totp = mode === '2fa';

  const silos = new Map<string, { silo: Any; state: Any; torrents: Any[] }>();
  if (mode !== 'empty') {
    silos.set('tracker-a', {
      silo: silo('tracker-a', 'Tracker A', 'tracker-a.example', { limits: { down_kib: 9766, up_kib: 7813 }, pinned: '203.0.113.21', indexers: [1], rules: { login_every_days: 30, last_login: past(26), notes: 'Films only.\nRead the upload rules first.' } }),
      state: state('tracker-a', { phase: 'running', parts: allOn(), torrent_ip: '203.0.113.21', web_ip: '203.0.113.21', port: 51413, checks: checks(), plug_test: plug(), torrents: 232, down_speed: 8.1e6, up_speed: 5.3e6, ratio: 2.41 }),
      torrents: torrents(232),
    });
    silos.set('tracker-b', {
      silo: silo('tracker-b', 'Tracker B', 'tracker-b.example', {
        pinned: '198.51.100.9', indexers: [2], has_proxy_url: true, spec: { web: { kind: 'proxy', via_vpn: true } },
        rules: { web_vpn_allowed: 'no', cross_seed_allowed: 'no', proxy_expires: future(9) },
      }),
      state: state('tracker-b', { phase: 'running', parts: allOn(), torrent_ip: '203.0.113.57', web_ip: '198.51.100.9', port: 0, checks: checks(), torrents: 41, up_speed: 310e3, ratio: 1.08 }),
      torrents: torrents(41),
    });
    silos.set('tracker-c', {
      silo: silo('tracker-c', 'Tracker C', 'tracker-c.example', { pinned: '203.0.113.90', rules: { vpn_allowed: 'unknown', cross_seed_allowed: 'unknown', login_every_days: 0 } }),
      state: state('tracker-c', {
        phase: 'blocked', reason: 'The website address changed from 203.0.113.90 to 203.0.113.94.', parts: { ...allOn(), qbit: part('exited') }, torrent_ip: '203.0.113.94', web_ip: '203.0.113.94',
        checks: checks({ pinned_ip: { ok: false, detail: 'Was 203.0.113.90, is now 203.0.113.94' } }), plug_test: plug(), torrents: 12, ratio: 0.87,
      }),
      torrents: torrents(12),
    });
    silos.set('tracker-d', {
      silo: silo('tracker-d', 'Tracker D with a long name', 'tracker-d.example', { rules: { web_vpn_allowed: 'unknown', login_every_days: 0 } }),
      state: state('tracker-d', {}),
      torrents: [],
    });
  }

  let settings: Any = { check_minutes: 5, min_free_gb: { video: 500, audio: 200 }, browser_idle_minutes: 30 };
  const AUTO = 'http://prowlarr:9696';
  const works = mode !== 'noprowlarr';
  const can_auto = mode !== 'oldcompose';
  const isAuto = (url: string) => can_auto && (!url || url === AUTO);
  let arr: Any = { prowlarr: { url: mode === 'manual' ? 'http://my-prowlarr:9696' : AUTO, has_key: works, auto: mode !== 'manual' && can_auto, can_auto }, apps: [{ id: 1, kind: 'sonarr', name: 'Sonarr', url: 'http://sonarr:8989', has_key: true }] };
  let setupNeeded = true;
  let trackers: Any[] = [
    { id: 1, name: 'Tracker A', definition: 'tracker-a', url: 'https://tracker-a.example/', enabled: true, problem: '' },
    { id: 2, name: 'Tracker B (API)', definition: 'tracker-b', url: 'https://tracker-b.example/', enabled: true, problem: '' },
    { id: 3, name: 'Tracker C', definition: 'tracker-c', url: 'https://tracker-c.example/', enabled: false, problem: 'It belongs to no silo, so it must stay off.' },
  ];
  let nextTracker = 4;
  const ownerOf = (id: number) => [...silos.values()].find((e) => e.silo.indexers.includes(id))?.silo.spec.slug ?? '';
  const seen = (t: Any) => ({ ...t, slug: ownerOf(t.id), problem: ownerOf(t.id) ? t.problem.replace(/^It belongs to no silo.*/, '') : t.problem });
  const lines: [number, string, string, string][] = [
    [0.01, 'tracker-c', 'alarm', 'The website address changed. Torrents were stopped.'], [0.02, 'tracker-a', 'info', 'The open port changed to 51413.'], [0.2, 'tracker-b', 'warn', 'A torrent was refused: it belongs to another tracker.'],
    [1.1, '', 'info', 'TIM started.'], [1.2, 'tracker-a', 'info', 'All safety checks passed. Torrents are on.'], [3, 'tracker-a', 'info', 'Plug test passed.'],
  ];
  const events: Any[] = lines.map(([d, slug, level, text], i) => ({ id: 100 - i, at: past(d), slug, level, text }));
  let nextEvent = 101;
  const log = (slug: string, level: string, text: string) => events.unshift({ id: nextEvent++, at: now(), slug, level, text });

  const later = (ms: number, f: () => void) => setTimeout(f, ms).unref();

  function start(slug: string) {
    const e = silos.get(slug)!;
    e.silo.enabled = true;
    Object.assign(e.state, { phase: 'starting', reason: '', checks: [], parts: { ...allOff(), vpn: part('running', 0), gate: part('running', 0) } });
    later(2500, () => {
      if (e.state.phase !== 'starting') return;
      const ip = `203.0.113.${100 + [...silos.keys()].indexOf(slug)}`;
      Object.assign(e.state, { phase: 'checking', torrent_ip: ip, web_ip: e.silo.web?.kind === 'proxy' ? '198.51.100.77' : ip, checks: checks().slice(0, 3) });
    });
    later(5500, () => {
      if (e.state.phase !== 'checking') return;
      e.silo.pinned_web_ip ||= e.state.web_ip;
      Object.assign(e.state, { phase: 'running', checks: checks(), parts: allOn(), port: 40022 });
      for (const t of trackers) if (t.waiting && ownerOf(t.id) === slug) Object.assign(t, { enabled: true, waiting: false });
      log(slug, 'info', 'All safety checks passed. Torrents are on.');
    });
  }
  function stop(slug: string) {
    const e = silos.get(slug)!;
    e.silo.enabled = false;
    Object.assign(e.state, { phase: 'stopped', reason: '', parts: allOff(), torrent_ip: '', web_ip: '', port: 0, up_speed: 0, down_speed: 0 });
  }

  function fromInput(slug: string, b: Any, old?: Any): Any {
    const s = silo(slug, b.name, '');
    const has: Any = {};
    const vpn: Any = {};
    for (const [k, v] of Object.entries<Any>(b.vpn ?? {})) {
      const secret = /KEY|PASSWORD|USER/.test(k);
      if (secret) has[k] = !!v || !!old?.has_vpn?.[k];
      vpn[k] = secret ? '' : v;
      if (v === null) {
        delete vpn[k];
        delete has[k];
      }
    }
    for (const k of Object.keys(old?.has_vpn ?? {})) if (!(k in (b.vpn ?? {})) && old.has_vpn[k]) has[k] = true;
    Object.assign(s.spec, { domains: b.domains, vpn, web: { kind: b.web.kind, via_vpn: b.web.via_vpn }, timezone: b.timezone, lang: b.lang, storage: b.storage });
    return { ...s, limits: b.limits ?? old?.limits ?? s.limits, has_vpn: has, has_proxy_url: b.web.kind === 'proxy' && (!!b.web.proxy_url || !!old?.has_proxy_url), rules: b.rules, indexers: b.indexers, cross: old?.cross ?? s.cross, pinned_web_ip: old?.pinned_web_ip ?? '' };
  }

  /** The same rule as the server: what is left out stays. */
  function update(old: Any, b: Any): Any {
    const l = b.limits;
    if (l && !(l.down_kib >= 0 && l.up_kib >= 0 && l.down_kib <= 12e6 && l.up_kib <= 12e6)) throw new Fail(400, 'The speed limit is not valid.');
    const { spec: p } = old;
    const all = { name: old.name, domains: p.domains, vpn: p.vpn, web: p.web, timezone: p.timezone, lang: p.lang, storage: p.storage, rules: old.rules, indexers: old.indexers, ...b };
    return { ...fromInput(p.slug, all, old), enabled: old.enabled };
  }

  async function trackerCall(e: Any, slug: string, method: string, id: string, action: string, b: Any): Promise<Any> {
    if (!works) throw new Fail(502, 'Prowlarr: it can’t be reached.');
    const running = e.state.phase === 'running';
    if (!id) {
      const d = DEFS.find((x) => x.id === b.definition);
      if (!d) throw new Fail(400, 'Prowlarr does not know this tracker.');
      const u = new URL(b.url);
      if (u.protocol !== 'https:' || !e.silo.spec.domains.some((x: string) => u.hostname === x || u.hostname.endsWith('.' + x))) throw new Fail(400, 'The address does not belong to this silo.');
      if (d.urls.length && !d.urls.includes(b.url)) throw new Fail(400, 'Choose one of the addresses that Prowlarr knows for this tracker.');
      if (trackers.some((t) => t.name.toLowerCase() === b.name.toLowerCase())) throw new Fail(409, 'Prowlarr already has a tracker with this name.');
      await new Promise((r) => setTimeout(r, 800));
      const t = { id: nextTracker++, name: b.name, definition: d.id, url: b.url, enabled: running, problem: '', waiting: !running };
      trackers.push(t);
      e.silo.indexers = [...e.silo.indexers, t.id];
      return { tracker: seen(t), findings: [{ level: 'info', where: 'Sonarr', text: `${b.name} is tied to its own torrent client.`, fix: false }], enabled: running, note: running ? '' : 'It is turned on when the silo runs.' };
    }
    const t = trackers.find((x) => x.id === Number(id));
    if (!t || ownerOf(t.id) !== slug) throw new Fail(404, 'This silo has no such tracker.');
    if (method === 'DELETE') {
      trackers = trackers.filter((x) => x !== t);
      e.silo.indexers = e.silo.indexers.filter((x: number) => x !== t.id);
      return {};
    }
    if (action !== 'disable' && !running) throw new Fail(409, 'Start the silo first.');
    await new Promise((r) => setTimeout(r, 500));
    if (action === 'test' && !t.enabled) throw new Fail(502, 'Prowlarr: the tracker did not accept the login.');
    if (action !== 'test') Object.assign(t, { enabled: action === 'enable', waiting: false });
    return { tracker: seen(t) };
  }

  class Fail extends Error {
    code: number;
    extra: Any;
    constructor(code: number, msg: string, extra: Any = {}) {
      super(msg);
      this.code = code;
      this.extra = extra;
    }
  }

  async function handle(method: string, path: string[], q: URLSearchParams, body: Any): Promise<Any> {
    const [a, b, c, d, f] = path;
    const M = (m: string, p: string) => method === m && a === p && !b;
    if (M('GET', 'session')) return { set_up: setUp, logged_in: loggedIn, totp: loggedIn ? totp : false };
    if (M('POST', 'setup')) {
      if (setUp) throw new Fail(409, 'A password has already been chosen.');
      setUp = loggedIn = true;
      return {};
    }
    if (M('POST', 'login')) {
      if (body.password !== 'demo-password') throw new Fail(401, 'Wrong password or code.');
      if (totp && !body.code) throw new Fail(401, 'Code required.', { need_code: true });
      if (totp && body.code !== '123456') throw new Fail(401, 'Wrong password or code.');
      loggedIn = true;
      return {};
    }
    if (!loggedIn) throw new Fail(401, 'Log in first.');
    if (M('POST', 'logout')) {
      loggedIn = false;
      return {};
    }
    if (M('POST', 'password')) {
      if (body.old !== 'demo-password') throw new Fail(401, 'Wrong password or code.');
      return {};
    }
    if (a === 'totp' && b === 'start') return { secret: 'JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP', url: 'otpauth://totp/TIM:admin?secret=JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP&issuer=TIM&algorithm=SHA1&digits=6&period=30' };
    if (a === 'totp') {
      if (body.code !== '123456') throw new Fail(400, 'That code is not right.');
      totp = b === 'confirm';
      return {};
    }
    if (M('GET', 'overview')) {
      for (const e of silos.values()) if (e.state.phase === 'running' && e.state.up_speed) e.state.up_speed = Math.round(e.state.up_speed * (0.95 + Math.random() * 0.1));
      return {
        silos: [...silos.values()].map(({ silo, state }) => ({ silo, state })), home_ip: '192.0.2.44',
        warnings: silos.size ? ['Tracker C: blocked by a safety check. Its torrents are stopped.', 'Two-step login is off. Turn it on in the settings.', 'Tracker B: the pull-the-plug test has never been run.', 'Tracker B: the proxy rental runs out in 9 days.', 'Little space left on “audio”: 240 GB free. Downloads pause below 200 GB.'] : null, storage: { video: '/srv/video', audio: '/srv/audio' }, version: 'dev',
      };
    }
    if (M('POST', 'stop-all')) {
      for (const s of silos.keys()) stop(s);
      log('', 'warn', 'Everything was stopped.');
      return {};
    }
    if (M('GET', 'events')) return { events: events.filter((e) => !q.get('slug') || e.slug === q.get('slug')).slice(0, Number(q.get('limit')) || 100) };
    if (a === 'settings') return method === 'PUT' ? (settings = body) : settings;
    if (a === 'arr') {
      if (b === 'indexers') return { indexers: trackers.map((t) => ({ id: t.id, name: t.name, enabled: t.enabled, host: new URL(t.url).hostname })) };
      const findings = [
        { level: 'alarm', where: 'Prowlarr', text: 'Tracker C has no proxy. It would not be searched through its silo.', fix: true },
        { level: 'warn', where: 'Sonarr', text: 'Tracker B is not tied to its own torrent client.', fix: true },
        { level: 'info', where: 'Radarr', text: 'Not set up.', fix: false },
      ];
      if (b === 'audit') return { findings };
      if (b === 'sync') return { changes: ['Prowlarr: Tracker C now uses its silo’s proxy', 'Sonarr: Tracker B now uses its own torrent client'], findings: findings.slice(2) };
      if (method === 'PUT') {
        const p = body.prowlarr;
        const prowlarr = !p ? arr.prowlarr : isAuto(p.url) ? { url: AUTO, has_key: works, auto: true, can_auto } : { url: p.url, has_key: !!p.url && (!!p.key || arr.prowlarr.has_key), auto: false, can_auto };
        arr = { prowlarr, apps: !body.apps ? arr.apps : body.apps.map((x: Any, i: number) => ({ id: x.id ?? 100 + i, kind: x.kind, name: x.name, url: x.url, has_key: !!x.key || arr.apps.some((o: Any) => o.id === x.id && o.has_key) })) };
        return {};
      }
      return arr;
    }
    if (a === 'prowlarr') {
      const problem = works ? '' : 'TIM can’t read Prowlarr’s key file. Is Prowlarr running?';
      if (b === 'setup') {
        await new Promise((r) => setTimeout(r, 900));
        const changes = works && setupNeeded ? ['Prowlarr: the general proxy was set', 'Prowlarr: sending usage data was turned off'] : [];
        setupNeeded = false;
        return { changes, problem };
      }
      const auto = arr.prowlarr.auto;
      return { auto, ready: auto && works, problem: auto ? problem : '', page_user: auto && works ? 'tim' : '', page_pass: auto && works ? 'DemoPasswordForThePage01' : '', own_login: auto && works };
    }
    if (a === 'trackers') {
      if (!works) throw new Fail(502, 'Prowlarr: it can’t be reached.');
      if (!b) return { trackers: trackers.map(seen) };
      if (!c) return { definitions: DEFS };
      const definition = DEFS.find((d) => d.id === c);
      if (!definition) throw new Fail(404, 'Prowlarr does not know this tracker.');
      return { definition, fields: FIELDS };
    }
    if (a === 'cross' && !b) {
      return {
        silos: [...silos.values()].map(({ silo: s }) => ({ slug: s.spec.slug, cross: s.cross, running: !!s.crossRunning, last_run: s.crossLast ?? (s.spec.slug === 'tracker-a' ? past(1) : '0001-01-01T00:00:00Z') })),
        results: silos.size ? [{ at: past(1), slug: 'tracker-a', name: 'Example.Open.Film.7.1080p.WEB.x264-DEMO', result: 'Added, now checking the files' }, { at: past(1.2), slug: 'tracker-a', name: 'Example.Open.Album.FLAC', result: 'No match' }] : [],
      };
    }
    if (a === 'cross') {
      const e = silos.get(b);
      if (!e) throw new Fail(404, 'There is no such silo.');
      if (c === 'run') {
        Object.assign(e.silo, { crossRunning: true, crossLast: now() });
        later(6000, () => (e.silo.crossRunning = false));
      } else e.silo.cross = { ...body, api_key: '' };
      return {};
    }
    if (a !== 'silos') throw new Fail(404, 'Not found.');
    if (!b) {
      if (silos.has(body.slug)) throw new Fail(409, 'A silo with this short name already exists.');
      silos.set(body.slug, { silo: fromInput(body.slug, body), state: state(body.slug), torrents: [] });
      const e = silos.get(body.slug)!;
      return { silo: e.silo, state: e.state };
    }
    const e = silos.get(b);
    if (!e) throw new Fail(404, 'There is no such silo.');
    if (!c) {
      if (method === 'DELETE') silos.delete(b);
      if (method === 'PUT') e.silo = update(e.silo, body);
      return { silo: e.silo, state: e.state };
    }
    switch (c) {
      case 'trackers': return trackerCall(e, b, method, d ?? '', f ?? '', body);
      case 'start': start(b); return { state: e.state };
      case 'stop': stop(b); return { state: e.state };
      case 'check': e.state.checks = e.state.checks.map((x: Any) => ({ ...x, at: now() })); return { state: e.state };
      case 'accept-address': e.silo.pinned_web_ip = e.state.web_ip; start(b); return { state: e.state };
      case 'browser-start': e.state.parts.browser = part('running', 0); return { state: e.state };
      case 'browser-stop': e.state.parts.browser = part('missing'); return { state: e.state };
      case 'browser-ticket': return { path: `/silo/${b}/browser/ticket-demo/` };
      case 'plugtest':
        await new Promise((r) => setTimeout(r, 4000));
        e.state.plug_test = { ...plug(), at: now() };
        return { plug_test: e.state.plug_test };
      case 'logs': return { logs: Array.from({ length: 60 }, (_, i) => `2026-01-01T12:00:${String(i).padStart(2, '0')}Z INFO [${q.get('part')}] line ${i + 1}`).join('\n') };
      case 'connect': return { guard: { host: 'tim', port: 8421, url_base: '/' + b, user: b, password: 'DemoPasswordForTheGuard01' }, proxy: { host: 'tim', port: 8422, user: b, password: 'DemoPasswordForTheProxy01' } };
      case 'torrents': {
        if (!d) {
          if (method === 'POST') throw new Fail(400, 'Refused: this torrent belongs to another tracker.');
          return { torrents: e.torrents };
        }
        const t = e.torrents.find((x) => x.hash === d);
        if (!t) throw new Fail(404, 'There is no such torrent.');
        if (f === 'delete') {
          if (t.owes_seed && !body.force) throw new Fail(409, 'This torrent still owes seed time.');
          e.torrents = e.torrents.filter((x) => x !== t);
          e.state.torrents = e.torrents.length;
        } else t.state = { pause: t.progress < 1 ? 'stoppedDL' : 'stoppedUP', resume: t.progress < 1 ? 'downloading' : 'stalledUP', recheck: 'checkingUP' }[f] ?? t.state;
        return {};
      }
    }
    throw new Fail(404, 'Not found.');
  }

  const middleware = async (req: IncomingMessage, res: ServerResponse, next: () => void) => {
    const u = new URL(req.url ?? '/', 'http://x');
    if (/^\/silo\/[^/]+\/browser\/ticket-demo\//.test(u.pathname)) {
      res.setHeader('Content-Type', 'text/html; charset=utf-8');
      res.setHeader('Content-Security-Policy', 'sandbox allow-scripts');
      res.end('<!doctype html><title>Pretend browser</title><body bgcolor="#334"><font color="#fff" face="sans-serif"><h1>Pretend browser</h1>The real one shows Firefox here.');
      return;
    }
    if (!u.pathname.startsWith('/api/')) return next();
    const chunks: Buffer[] = [];
    for await (const x of req) chunks.push(x as Buffer);
    const raw = Buffer.concat(chunks).toString();
    let code = 200;
    let out: Any;
    try {
      if (req.method !== 'GET' && req.headers['x-tim'] !== '1') throw new Fail(403, 'The header X-TIM is missing.');
      const json = /json/.test(req.headers['content-type'] ?? '');
      out = await handle(req.method ?? 'GET', u.pathname.slice(5).split('/').map(decodeURIComponent), u.searchParams, json && raw ? JSON.parse(raw) : {});
    } catch (x) {
      code = x instanceof Fail ? x.code : 500;
      out = { error: x instanceof Error ? x.message : 'Something went wrong.', ...(x instanceof Fail ? x.extra : {}) };
    }
    res.statusCode = code;
    res.setHeader('Content-Type', 'application/json');
    res.end(JSON.stringify(out));
  };

  return {
    name: 'tim-mock-api',
    apply: 'serve',
    configureServer(s) {
      s.middlewares.use(middleware);
    },
    configurePreviewServer(s) {
      // Same rules as the real server, so a broken rule shows up here.
      s.middlewares.use((_req, res, next) => {
        res.setHeader('Content-Security-Policy', CSP);
        next();
      });
      s.middlewares.use(middleware);
    },
  };
}

