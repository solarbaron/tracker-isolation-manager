// The page's own flat view of the data. lib/api.ts turns the server's answers
// into these, so the rest of the page never sees a missing list or field.

export type Phase = 'stopped' | 'starting' | 'checking' | 'running' | 'blocked' | 'failed';
export type YesNo = 'yes' | 'no' | 'unknown';
export type WebKind = 'vpn' | 'proxy' | 'home';

export interface Rules {
  vpn_allowed: YesNo;
  web_vpn_allowed: YesNo;
  cross_seed_allowed: YesNo;
  min_seed_hours: number;
  min_ratio: number;
  login_every_days: number;
  last_login: string | null;
  proxy_expires: string | null;
  allowed_clients: string;
  notes: string;
}

export interface Cross {
  share: boolean;
  receive: boolean;
  link_type: 'hardlink' | 'reflink';
  match: 'strict' | 'flexible';
  delay_secs: number;
  limit: number;
  library: Record<string, string[]>;
}

export interface WebExit {
  kind: WebKind;
  proxy_url: string;
  via_vpn: boolean;
}

export interface Silo {
  slug: string;
  name: string;
  enabled: boolean;
  domains: string[];
  vpn: Record<string, string>;
  has_vpn: Record<string, boolean>;
  web: WebExit;
  has_proxy_url: boolean;
  timezone: string;
  lang: string;
  storage: string[];
  indexers: number[];
  rules: Rules;
  cross: Cross;
  pinned_web_ip: string;
}

export interface SiloInput {
  slug?: string;
  name: string;
  domains: string[];
  vpn: Record<string, string | null>;
  web: WebExit;
  timezone: string;
  lang: string;
  storage: string[];
  rules: Rules;
  indexers: number[];
}

export interface Part {
  state: string;
  since: string;
  broken: boolean;
}

export interface Check {
  name: string;
  ok: boolean;
  detail: string;
  at: string;
}

export interface PlugTest {
  at: string;
  ok: boolean;
  details: Check[];
}

export interface State {
  slug: string;
  phase: Phase;
  reason: string;
  parts: Record<string, Part>;
  torrent_ip: string;
  web_ip: string;
  port: number;
  checks: Check[];
  plug_test: PlugTest | null;
  torrents: number;
  down_speed: number;
  up_speed: number;
  ratio: number;
  free_space: Record<string, number>;
}

export interface Entry {
  silo: Silo;
  state: State;
}

export interface Overview {
  silos: Entry[];
  home_ip: string;
  warnings: string[];
  storage: Record<string, string>;
  version: string;
}

export interface Session {
  set_up: boolean;
  logged_in: boolean;
  totp: boolean;
}

export interface Torrent {
  hash: string;
  name: string;
  size: number;
  progress: number;
  state: string;
  ratio: number;
  up_speed: number;
  down_speed: number;
  category: string;
  added_on: number;
  seed_time: number;
  save_path: string;
  owes_seed: boolean;
}

export interface TimEvent {
  id: number;
  at: string;
  slug: string;
  level: 'info' | 'warn' | 'alarm';
  text: string;
}

export interface Connect {
  guard: { host: string; port: number; url_base: string; user: string; password: string };
  proxy: { host: string; port: number; user: string; password: string };
}

export type AppKind = 'sonarr' | 'radarr' | 'lidarr';
export interface ArrApp {
  id: string | number;
  kind: AppKind;
  name: string;
  url: string;
  has_key: boolean;
}
export interface Arr {
  prowlarr: { url: string; has_key: boolean };
  apps: ArrApp[];
}
export interface Indexer {
  id: number;
  name: string;
  enabled: boolean;
  host: string;
}
export interface Finding {
  level: string;
  where: string;
  text: string;
  fix: boolean;
}

export interface CrossSilo {
  slug: string;
  cross: Cross;
  running: boolean;
  last_run: string;
}
export interface CrossResult {
  at: string;
  slug: string;
  name: string;
  result: string;
}

export interface Settings {
  check_minutes: number;
  min_free_gb: Record<string, number>;
  browser_idle_minutes: number;
}
