// All the places where a technical name becomes plain words.
import { ago, daysUntil, duration, parseTime, plural } from './format.ts';
import type { Entry, Phase, Silo, State } from './types.ts';

export const PHASE: Record<Phase, { word: string; tone: Tone; icon: string; help: string }> = {
  running: { word: 'Running', tone: 'ok', icon: 'check', help: 'All safety checks passed.' },
  starting: { word: 'Starting', tone: 'busy', icon: 'spinner', help: 'The VPN is connecting. Torrents are still off.' },
  checking: { word: 'Checking', tone: 'busy', icon: 'spinner', help: 'Safety checks are running. Torrents wait for them.' },
  stopped: { word: 'Stopped', tone: 'idle', icon: 'pause', help: 'Nothing runs. Nothing goes out.' },
  blocked: { word: 'Blocked', tone: 'bad', icon: 'shield', help: 'A safety check failed, so the torrents were stopped.' },
  failed: { word: 'Broken', tone: 'warn', icon: 'alert', help: 'Something did not work. This is not a leak.' },
};
export type Tone = 'ok' | 'busy' | 'idle' | 'bad' | 'warn';

export const phaseOf = (p: string) => PHASE[p as Phase] ?? { word: p, tone: 'idle' as Tone, icon: 'pause', help: '' };

const CHECKS: Record<string, [string, string]> = {
  torrent_ip: ['Torrent address', 'Can we see which address the torrents use?'],
  web_ip: ['Website address', 'Can we see which address the website sees?'],
  not_home: ['Not your home', 'Neither address may be your home address.'],
  unique_ip: ['Not shared', 'No other silo may use the same address.'],
  pinned_ip: ['Same website address as before', 'A sudden change can look like a stolen account.'],
  settings: ['Torrent client settings', 'The safe settings are still on.'],
  probe_tunnel_up: ['No way around the VPN', ''],
  probe_browser: ['Browser has no other way out', ''],
  vpn_stopped: ['VPN turned off', ''],
  probe_tunnel_down: ['Nothing gets out with the VPN off', ''],
  torrent_exit_dead: ['Torrents are cut off', ''],
  web_exit_dead: ['Website is cut off', ''],
  vpn_stayed_off: ['VPN stayed off during the test', ''],
  vpn_restarted: ['VPN on again', ''],
  back: ['Back to normal', ''],
};
export function checkWords(name: string): [string, string] {
  if (CHECKS[name]) return CHECKS[name];
  const t = name.replace(/[_-]+/g, ' ').trim();
  return [t.charAt(0).toUpperCase() + t.slice(1), ''];
}

export const PARTS: [string, string, string][] = [
  ['vpn', 'VPN', 'The only way out for torrents'],
  ['gate', 'Gate', 'The only way out for the website'],
  ['qbit', 'Torrent client', 'qBittorrent'],
  ['browser', 'Browser', 'Runs only while you use it'],
  ['cross', 'Cross-seed', 'Finds files you can also seed here'],
];

export function partWords(state: string | undefined): { word: string; tone: Tone } {
  switch (state) {
    case 'running':
      return { word: 'On', tone: 'ok' };
    case 'restarting':
      return { word: 'Restarting', tone: 'busy' };
    case 'created':
    case 'exited':
    case 'paused':
      return { word: 'Off', tone: 'idle' };
    case 'dead':
      return { word: 'Broken', tone: 'bad' };
    default:
      return { word: 'Off', tone: 'idle' };
  }
}

const TSTATE: [RegExp, string, Tone, string][] = [
  [/^error$/, 'Error', 'bad', 'alert'],
  [/^missingFiles$/, 'Files missing', 'bad', 'alert'],
  [/^(stalledDL|metaDL|forcedMetaDL)$/, 'Waiting for data', 'busy', 'down'],
  [/^(downloading|forcedDL|allocating)$/, 'Downloading', 'busy', 'down'],
  [/^stalledUP$/, 'Seeding, quiet now', 'ok', 'up'],
  [/^(uploading|forcedUP)$/, 'Seeding', 'ok', 'up'],
  [/^(pausedDL|stoppedDL)$/, 'Paused, not finished', 'idle', 'pause'],
  [/^(pausedUP|stoppedUP)$/, 'Paused, finished', 'idle', 'pause'],
  [/^queued/, 'In line', 'idle', 'clock'],
  [/^checking/, 'Checking files', 'busy', 'refresh'],
  [/^moving$/, 'Moving files', 'busy', 'refresh'],
];
export function torrentWords(state: string): { word: string; tone: Tone; icon: string } {
  for (const [re, word, tone, icon] of TSTATE) if (re.test(state)) return { word, tone, icon };
  return { word: state || 'Unknown', tone: 'idle', icon: 'clock' };
}

export function webExitWords(s: Silo): string {
  if (s.web.kind === 'home') return 'your home address';
  if (s.web.kind === 'proxy') return s.web.via_vpn ? 'fixed proxy, reached through the VPN' : 'fixed proxy';
  return 'same VPN as torrents';
}

export interface Reminder {
  tone: 'bad' | 'warn' | 'info';
  text: string;
  tab: string;
}

export function reminders({ silo, state }: Entry, now = Date.now()): Reminder[] {
  const out: Reminder[] = [];
  const add = (tone: Reminder['tone'], text: string, tab = '') => out.push({ tone, text, tab });
  const r = silo.rules;

  if (r.vpn_allowed === 'no') add('bad', 'This tracker forbids VPNs for torrents', 'rules');
  if (r.web_vpn_allowed === 'no' && silo.web.kind === 'vpn') add('bad', 'This tracker forbids VPNs on its website, but the website uses the VPN', 'settings');

  const p = state.plug_test;
  if (!p) add('warn', 'Plug test never run');
  else if (!p.ok) add('bad', 'Plug test failed');
  else if (now - new Date(p.at).getTime() > 30 * 86400_000) add('info', `Last plug test was ${ago(p.at, now)}`);

  if (r.login_every_days > 0) {
    if (!r.last_login) add('warn', 'Login date not filled in', 'rules');
    else {
      const left = daysUntil(new Date(new Date(r.last_login).getTime() + r.login_every_days * 86400_000).toISOString(), now) ?? 0;
      if (left < 0) add('bad', `Login is ${plural(-left, 'day')} late`, 'browser');
      else if (left <= 7) add('warn', left === 0 ? 'Login due today' : `Login due in ${plural(left, 'day')}`, 'browser');
    }
  }
  if (silo.web.kind === 'proxy') {
    const left = daysUntil(r.proxy_expires, now);
    if (left === null) add('info', 'Proxy end date not filled in', 'rules');
    else if (left < 0) add('bad', 'Proxy rental has ended', 'rules');
    else if (left <= 14) add('warn', left === 0 ? 'Proxy rental ends today' : `Proxy rental ends in ${plural(left, 'day')}`, 'rules');
  }
  if (state.phase === 'running' && !state.port) add('info', 'No open port: other people can’t connect to you', 'settings');
  if (r.vpn_allowed === 'unknown' || (r.web_vpn_allowed === 'unknown' && silo.web.kind === 'vpn')) add('info', 'Check the tracker’s VPN rules', 'rules');
  return out;
}

/** One sentence for the top of the dashboard. */
export function summary(list: Entry[]): { text: string; tone: Tone } {
  if (!list.length) return { text: 'No silos yet', tone: 'idle' };
  const n = (p: Phase) => list.filter((e) => e.state.phase === p).length;
  const bits: string[] = [];
  const blocked = n('blocked');
  const failed = n('failed');
  const busy = n('starting') + n('checking');
  const running = n('running');
  const stopped = n('stopped');
  if (running === list.length) {
    return { text: list.length === 1 ? 'Your silo is running and sealed' : `All ${list.length} silos are running and sealed`, tone: 'ok' };
  }
  if (blocked) bits.push(`${blocked} blocked`);
  if (failed) bits.push(`${failed} broken`);
  if (busy) bits.push(`${busy} starting`);
  if (running) bits.push(`${running} running`);
  if (stopped) bits.push(`${stopped} stopped`);
  return { text: bits.join(', '), tone: blocked ? 'bad' : failed ? 'warn' : busy ? 'busy' : running ? 'ok' : 'idle' };
}

export function partSince(s: State, part: string): string {
  const p = s.parts[part];
  const d = p?.state === 'running' ? parseTime(p.since) : null;
  return d ? duration((Date.now() - d.getTime()) / 1000) : '';
}
