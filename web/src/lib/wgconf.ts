// Reads a WireGuard .conf file, inside the page. Nothing is sent anywhere.

export interface WgConf {
  privateKey: string;
  addresses: string; // IPv4 only, comma separated
  publicKey: string;
  presharedKey: string;
  endpointHost: string;
  endpointPort: string;
  mtu: string;
  notes: string[]; // things the person should know
}

export type WgResult = { ok: true; conf: WgConf } | { ok: false; error: string };

const KEY = /^[A-Za-z0-9+/]{42}[AEIMQUYcgkosw480]=$/;
const V4 = /^(\d{1,3})\.(\d{1,3})\.(\d{1,3})\.(\d{1,3})(\/\d{1,2})?$/;

export function isIPv4(s: string): boolean {
  const m = V4.exec(s);
  return !!m && !s.includes('/') && m.slice(1, 5).every((x) => Number(x) <= 255);
}

function isIPv4Net(s: string): boolean {
  const m = V4.exec(s);
  return !!m && m.slice(1, 5).every((x) => Number(x) <= 255) && (!m[5] || Number(m[5].slice(1)) <= 32);
}

export const isWgKey = (s: string) => KEY.test(s);

export function parseWgConf(text: string): WgResult {
  const fail = (error: string): WgResult => ({ ok: false, error });
  if (text.length > 64_000) return fail('This file is too big to be a WireGuard file.');
  let section = '';
  let peers = 0;
  const iface = new Map<string, string[]>();
  const peer = new Map<string, string[]>();
  for (const raw of text.replace(/^﻿/, '').split(/\r\n|\r|\n/)) {
    const line = raw.replace(/[#;].*$/, '').trim();
    if (!line) continue;
    const head = /^\[(.+)\]$/.exec(line);
    if (head) {
      section = head[1].trim().toLowerCase();
      if (section === 'peer') peers++;
      continue;
    }
    const eq = line.indexOf('=');
    if (eq < 1) continue;
    const key = line.slice(0, eq).trim().toLowerCase();
    const value = line.slice(eq + 1).trim();
    // A second [Peer] block would silently overwrite the first one.
    const into = section === 'interface' ? iface : section === 'peer' && peers === 1 ? peer : null;
    if (into && value) into.set(key, [...(into.get(key) ?? []), value]);
  }
  if (!iface.size && !peer.size) {
    return fail('This does not look like a WireGuard file. It should contain the lines [Interface] and [Peer].');
  }
  const one = (m: Map<string, string[]>, k: string) => m.get(k)?.[0] ?? '';
  const notes: string[] = [];

  const privateKey = one(iface, 'privatekey');
  if (!privateKey) return fail('There is no PrivateKey in the [Interface] part.');
  if (!isWgKey(privateKey)) return fail('The PrivateKey is not complete. It should be 44 characters and end with “=”.');

  const all = (iface.get('address') ?? []).flatMap((v) => v.split(',')).map((v) => v.trim()).filter(Boolean);
  const v4 = all.filter(isIPv4Net).map((a) => (a.includes('/') ? a : a + '/32'));
  if (all.some((a) => a.includes(':'))) notes.push('The IPv6 address was left out on purpose. Silos only use IPv4.');
  if (!v4.length) return fail('There is no IPv4 Address in the [Interface] part.');

  const publicKey = one(peer, 'publickey');
  if (publicKey && !isWgKey(publicKey)) return fail('The PublicKey is not complete. It should be 44 characters and end with “=”.');
  const presharedKey = one(peer, 'presharedkey');
  if (presharedKey && !isWgKey(presharedKey)) return fail('The PresharedKey is not complete.');

  let endpointHost = '';
  let endpointPort = '';
  const ep = one(peer, 'endpoint');
  if (ep) {
    const m = /^(\[[0-9a-fA-F:.]+\]|[^:\s]+):(\d{1,5})$/.exec(ep);
    if (!m || Number(m[2]) < 1 || Number(m[2]) > 65535) return fail('The Endpoint should look like 203.0.113.5:51820.');
    endpointHost = m[1].replace(/^\[|\]$/g, '');
    endpointPort = String(Number(m[2]));
    if (endpointHost.includes(':')) {
      notes.push('The server address is IPv6. Silos only use IPv4, so pick a server file with an IPv4 address.');
    } else if (!isIPv4(endpointHost)) {
      notes.push(`The file names the server “${endpointHost}”. A silo needs its number address (like 203.0.113.5). Your VPN company can show it.`);
    }
  }
  if (peers > 1) notes.push('The file has more than one [Peer]. Only the first one is used.');

  let mtu = one(iface, 'mtu');
  if (mtu && !(Number(mtu) >= 576 && Number(mtu) <= 9000)) mtu = '';

  return { ok: true, conf: { privateKey, addresses: v4.join(','), publicKey, presharedKey, endpointHost, endpointPort, mtu, notes } };
}
