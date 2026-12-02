import type {
  Arr, Connect, Cross, CrossResult, CrossSilo, Entry, Finding, Indexer, Overview, PlugTest, Rules,
  Session, Settings, Silo, SiloInput, State, TimEvent, Torrent,
} from './types.ts';

export class ApiError extends Error {
  status: number;
  body: Record<string, unknown>;
  constructor(status: number, message: string, body: Record<string, unknown> = {}) {
    super(message);
    this.status = status;
    this.body = body;
  }
}

let onLoggedOut = () => {};
export function whenLoggedOut(f: () => void) {
  onLoggedOut = f;
}

async function call<T>(method: string, path: string, body?: unknown, quiet401 = false): Promise<T> {
  const headers: Record<string, string> = { Accept: 'application/json' };
  let payload: BodyInit | undefined;
  if (method !== 'GET') headers['X-TIM'] = '1';
  if (body instanceof FormData) {
    payload = body;
  } else if (body !== undefined) {
    headers['Content-Type'] = 'application/json';
    payload = JSON.stringify(body);
  }
  let res: Response;
  try {
    res = await fetch('/api/' + path, { method, headers, body: payload, credentials: 'same-origin', cache: 'no-store' });
  } catch {
    throw new ApiError(0, 'Can’t reach the server. Check that TIM is running and that you are on the right network.');
  }
  let data: any = {};
  const text = await res.text();
  if (text) {
    try {
      data = JSON.parse(text);
    } catch {
      data = {};
    }
  }
  if (!res.ok) {
    if (res.status === 401 && !quiet401) onLoggedOut();
    throw new ApiError(res.status, String(data?.error || `The server answered with error ${res.status}.`), data ?? {});
  }
  return data as T;
}

// ---- turning the server's answers into the page's types ----

const list = <T>(x: unknown): T[] => (Array.isArray(x) ? (x as T[]) : []);
const obj = <T>(x: unknown): Record<string, T> => (x && typeof x === 'object' ? (x as Record<string, T>) : {});

export function emptyRules(): Rules {
  return {
    vpn_allowed: 'unknown', web_vpn_allowed: 'unknown', cross_seed_allowed: 'unknown',
    min_seed_hours: 0, min_ratio: 0, login_every_days: 0, last_login: null, proxy_expires: null,
    allowed_clients: '', notes: '',
  };
}

function normCross(c: any): Cross {
  const library: Record<string, string[]> = {};
  for (const [k, v] of Object.entries(obj<unknown>(c?.library))) library[k] = list<string>(v);
  return {
    share: !!c?.share, receive: !!c?.receive,
    link_type: c?.link_type === 'reflink' ? 'reflink' : 'hardlink',
    match: c?.match === 'flexible' ? 'flexible' : 'strict',
    delay_secs: c?.delay_secs || 60, limit: c?.limit || 50, library,
  };
}

function normSilo(raw: any): Silo {
  const s = raw?.spec ?? raw ?? {};
  const r = raw?.rules ?? {};
  return {
    slug: s.slug ?? raw?.slug ?? '',
    name: raw?.name || s.slug || '',
    enabled: !!raw?.enabled,
    domains: list(s.domains),
    vpn: { ...obj<string>(s.vpn) },
    has_vpn: { ...obj<boolean>(raw?.has_vpn ?? s.has_vpn) },
    web: { kind: s.web?.kind ?? 'vpn', proxy_url: '', via_vpn: !!s.web?.via_vpn },
    has_proxy_url: !!(raw?.has_proxy_url ?? s.has_proxy_url ?? s.web?.has_proxy_url),
    timezone: s.timezone ?? '',
    lang: s.lang ?? '',
    storage: list(s.storage),
    indexers: list(raw?.indexers),
    rules: {
      ...emptyRules(), ...r,
      vpn_allowed: r.vpn_allowed || 'unknown',
      web_vpn_allowed: r.web_vpn_allowed || 'unknown',
      cross_seed_allowed: r.cross_seed_allowed || 'unknown',
      last_login: r.last_login ?? null,
      proxy_expires: r.proxy_expires ?? null,
    },
    cross: normCross(raw?.cross),
    pinned_web_ip: raw?.pinned_web_ip ?? '',
  };
}

function normPlug(p: any): PlugTest | null {
  if (!p) return null;
  return { at: p.at ?? '', ok: !!p.ok, details: list(p.details) };
}

function normState(s: any, slug = ''): State {
  const parts: State['parts'] = {};
  for (const [k, v] of Object.entries(obj<any>(s?.parts))) {
    parts[k] = { state: v?.state ?? 'missing', since: v?.since ?? '', broken: !!v?.broken };
  }
  return {
    slug: s?.slug || slug,
    phase: s?.phase || 'stopped',
    reason: s?.reason ?? '',
    parts,
    torrent_ip: s?.torrent_ip ?? '',
    web_ip: s?.web_ip ?? '',
    port: s?.port ?? 0,
    checks: list(s?.checks),
    plug_test: normPlug(s?.plug_test),
    torrents: s?.torrents ?? 0,
    down_speed: s?.down_speed ?? 0,
    up_speed: s?.up_speed ?? 0,
    ratio: s?.ratio ?? 0,
    free_space: obj<number>(s?.free_space),
  };
}

function normEntry(e: any): Entry {
  const silo = normSilo(e?.silo);
  return { silo, state: normState(e?.state, silo.slug) };
}

/** Everything the server needs when only a part of a silo changes. */
export function toInput(s: Silo): SiloInput {
  return {
    name: s.name, domains: [...s.domains], vpn: { ...s.vpn }, web: { ...s.web },
    timezone: s.timezone, lang: s.lang, storage: [...s.storage], rules: { ...s.rules }, indexers: [...s.indexers],
  };
}

const enc = encodeURIComponent;

export const api = {
  session: () => call<Session>('GET', 'session', undefined, true),
  setup: (password: string) => call('POST', 'setup', { password }, true),
  login: (password: string, code: string) => call('POST', 'login', { password, code }, true),
  logout: () => call('POST', 'logout', {}),
  // A wrong password here must not look like the end of the session.
  password: (old: string, next: string) => call('POST', 'password', { old, new: next }, true),
  totpStart: () => call<{ secret: string; url: string }>('POST', 'totp/start', {}),
  totpConfirm: (code: string) => call('POST', 'totp/confirm', { code }, true),
  totpDisable: (password: string, code: string) => call('POST', 'totp/disable', { password, code }, true),

  overview: async (): Promise<Overview> => {
    const o = await call<any>('GET', 'overview');
    return {
      silos: list<any>(o.silos).map(normEntry),
      home_ip: o.home_ip ?? '',
      warnings: list(o.warnings),
      storage: obj<string>(o.storage),
      version: o.version ?? '',
    };
  },
  silo: async (slug: string) => normEntry(await call('GET', `silos/${enc(slug)}`)),
  createSilo: async (s: SiloInput) => normEntry(await call('POST', 'silos', s)),
  updateSilo: async (slug: string, s: SiloInput) => normEntry(await call('PUT', `silos/${enc(slug)}`, s)),
  deleteSilo: (slug: string) => call('DELETE', `silos/${enc(slug)}`, { confirm: slug }),
  act: async (slug: string, action: 'start' | 'stop' | 'check' | 'accept-address' | 'browser-start' | 'browser-stop') => {
    const r = await call<any>('POST', `silos/${enc(slug)}/${action}`, {});
    return r?.state ? normState(r.state, slug) : null;
  },
  plugTest: async (slug: string) => normPlug((await call<any>('POST', `silos/${enc(slug)}/plugtest`, {})).plug_test),
  browserTicket: async (slug: string) => {
    const { path } = await call<{ path: string }>('POST', `silos/${enc(slug)}/browser-ticket`, {});
    // Only ever an address on this server.
    if (typeof path !== 'string' || !/^\/(?![\/\\])/.test(path)) throw new ApiError(0, 'The server gave an odd browser address.');
    return path;
  },
  logs: async (slug: string, part: string) => (await call<any>('GET', `silos/${enc(slug)}/logs?part=${enc(part)}`)).logs ?? '',
  connect: (slug: string) => call<Connect>('GET', `silos/${enc(slug)}/connect`),

  torrents: async (slug: string) => list<Torrent>((await call<any>('GET', `silos/${enc(slug)}/torrents`)).torrents),
  upload: (slug: string, file: File, category: string) => {
    const f = new FormData();
    f.append('file', file, file.name);
    if (category) f.append('category', category);
    return call('POST', `silos/${enc(slug)}/torrents`, f);
  },
  torrentAct: (slug: string, hash: string, action: 'pause' | 'resume' | 'recheck') =>
    call('POST', `silos/${enc(slug)}/torrents/${enc(hash)}/${action}`, {}),
  torrentDelete: (slug: string, hash: string, files: boolean, force: boolean) =>
    call('POST', `silos/${enc(slug)}/torrents/${enc(hash)}/delete`, { files, force }),

  events: async (slug: string, limit: number) =>
    list<TimEvent>((await call<any>('GET', `events?slug=${enc(slug)}&limit=${limit}`)).events),
  stopAll: () => call('POST', 'stop-all', {}),

  arr: async (): Promise<Arr> => {
    const a = await call<any>('GET', 'arr');
    return { prowlarr: { url: a.prowlarr?.url ?? '', has_key: !!a.prowlarr?.has_key }, apps: list(a.apps) };
  },
  saveArr: (body: unknown) => call('PUT', 'arr', body),
  indexers: async () => list<Indexer>((await call<any>('GET', 'arr/indexers')).indexers),
  audit: async () => list<Finding>((await call<any>('POST', 'arr/audit', {})).findings),
  sync: async () => {
    const r = await call<any>('POST', 'arr/sync', {});
    return { changes: list<string>(r.changes), findings: list<Finding>(r.findings) };
  },

  cross: async () => {
    const c = await call<any>('GET', 'cross');
    return {
      silos: list<any>(c.silos).map((s): CrossSilo => ({ slug: s.slug, cross: normCross(s.cross), running: !!s.running, last_run: s.last_run ?? '' })),
      results: list<CrossResult>(c.results),
    };
  },
  saveCross: (slug: string, c: Cross) => call('PUT', `cross/${enc(slug)}`, c),
  runCross: (slug: string) => call('POST', `cross/${enc(slug)}/run`, {}),

  settings: async (): Promise<Settings> => {
    const s = await call<any>('GET', 'settings');
    return { check_minutes: s.check_minutes ?? 5, min_free_gb: { ...obj<number>(s.min_free_gb) }, browser_idle_minutes: s.browser_idle_minutes ?? 0 };
  },
  saveSettings: (s: Settings) => call('PUT', 'settings', s),
};

export function message(e: unknown): string {
  return e instanceof Error ? e.message : 'Something went wrong.';
}
