import { isIPv4, isWgKey, type WgConf } from './wgconf.ts';

// Only settings the server accepts (spec.GluetunEnv) are ever produced here.

export type PresetId = 'proton' | 'pia' | 'airvpn' | 'mullvad' | 'custom' | 'other';
export type PlaceKey = 'SERVER_COUNTRIES' | 'SERVER_REGIONS' | 'SERVER_CITIES' | 'SERVER_HOSTNAMES' | 'SERVER_NAMES';

export interface Preset {
  id: PresetId;
  label: string;
  blurb: string;
  provider: string;
  types: ('wireguard' | 'openvpn')[];
  port: 'auto' | 'manual' | 'none';
  places: PlaceKey[];
}

export const PRESETS: Preset[] = [
  { id: 'proton', label: 'ProtonVPN', blurb: 'Opens a port by itself', provider: 'protonvpn', types: ['wireguard', 'openvpn'], port: 'auto', places: ['SERVER_COUNTRIES', 'SERVER_CITIES', 'SERVER_NAMES'] },
  { id: 'pia', label: 'PIA', blurb: 'Private Internet Access. Opens a port by itself', provider: 'private internet access', types: ['openvpn'], port: 'auto', places: ['SERVER_REGIONS', 'SERVER_HOSTNAMES'] },
  { id: 'airvpn', label: 'AirVPN', blurb: 'You type the port in once', provider: 'airvpn', types: ['wireguard'], port: 'manual', places: ['SERVER_COUNTRIES', 'SERVER_CITIES', 'SERVER_NAMES'] },
  { id: 'mullvad', label: 'Mullvad', blurb: 'No open port', provider: 'mullvad', types: ['wireguard'], port: 'none', places: ['SERVER_COUNTRIES', 'SERVER_CITIES', 'SERVER_HOSTNAMES'] },
  { id: 'custom', label: 'WireGuard file', blurb: 'Any company, or your own server', provider: 'custom', types: ['wireguard'], port: 'manual', places: [] },
  { id: 'other', label: 'Another company', blurb: 'OpenVPN with user name and password', provider: '', types: ['openvpn'], port: 'manual', places: ['SERVER_COUNTRIES', 'SERVER_REGIONS', 'SERVER_CITIES', 'SERVER_HOSTNAMES'] },
];

export const OTHER_PROVIDERS = [
  'expressvpn', 'fastestvpn', 'giganews', 'hidemyass', 'ipvanish', 'ivpn', 'nordvpn', 'perfect privacy', 'privado',
  'privatevpn', 'purevpn', 'slickvpn', 'surfshark', 'torguard', 'vpn unlimited', 'vyprvpn', 'windscribe',
];
// Companies whose port gluetun can ask for by itself.
const AUTO_PORT = new Set(['protonvpn', 'private internet access', 'perfect privacy', 'privatevpn']);

export const PLACE_LABEL: Record<PlaceKey, [string, string]> = {
  SERVER_COUNTRIES: ['Country', 'In English, for example Switzerland'],
  SERVER_REGIONS: ['Region', 'As your VPN company writes it, for example Switzerland'],
  SERVER_CITIES: ['City', 'Optional, for example Zurich'],
  SERVER_HOSTNAMES: ['Server', 'Best to fill in, so the address stays the same'],
  SERVER_NAMES: ['Server name', 'Best to fill in, so the address stays the same. For example CH#12'],
};

export interface VpnDraft {
  preset: PresetId;
  type: 'wireguard' | 'openvpn';
  /** Always use the one server from the file. */
  exact: boolean;
  autoPort: boolean;
  otherProvider: string;
  env: Record<string, string>;
  /** Secrets the server already has. */
  has: Record<string, boolean>;
  /** What it had when editing began. */
  stored: string[];
}

export const presetOf = (d: VpnDraft) => PRESETS.find((p) => p.id === d.preset)!;
export const isSecretKey = (k: string) => /KEY|PASSWORD|USER/.test(k);

const FIELDS = [
  'WIREGUARD_PRIVATE_KEY', 'WIREGUARD_ADDRESSES', 'WIREGUARD_PRESHARED_KEY', 'WIREGUARD_PUBLIC_KEY', 'WIREGUARD_ENDPOINT_IP',
  'WIREGUARD_ENDPOINT_PORT', 'WIREGUARD_MTU', 'OPENVPN_USER', 'OPENVPN_PASSWORD', 'SERVER_COUNTRIES', 'SERVER_REGIONS',
  'SERVER_CITIES', 'SERVER_HOSTNAMES', 'SERVER_NAMES', 'FIREWALL_VPN_INPUT_PORTS',
];

export function newVpn(): VpnDraft {
  return {
    preset: 'proton', type: 'wireguard', exact: false, autoPort: true, otherProvider: '',
    env: Object.fromEntries(FIELDS.map((k) => [k, ''])), has: {}, stored: [],
  };
}

export function choosePreset(d: VpnDraft, id: PresetId) {
  d.preset = id;
  const p = presetOf(d);
  if (!p.types.includes(d.type)) d.type = p.types[0];
  if (id === 'custom') d.exact = true;
  else if (!d.env.WIREGUARD_ENDPOINT_IP) d.exact = false;
  if (id === 'proton' && !d.env.WIREGUARD_ADDRESSES) d.env.WIREGUARD_ADDRESSES = '10.2.0.2/32';
}

export function readVpn(vpn: Record<string, string>, has: Record<string, boolean>): VpnDraft {
  const d = newVpn();
  for (const k of FIELDS) d.env[k] = vpn[k] ?? '';
  d.has = { ...has };
  d.stored = Object.keys(has).filter((k) => has[k]);
  d.type = vpn.VPN_TYPE === 'openvpn' ? 'openvpn' : 'wireguard';
  const provider = vpn.VPN_SERVICE_PROVIDER ?? '';
  d.exact = provider === 'custom';
  d.autoPort = isOn(vpn.VPN_PORT_FORWARDING);
  const named = provider === 'custom' ? vpn.VPN_PORT_FORWARDING_PROVIDER ?? '' : provider;
  const p = PRESETS.find((x) => x.provider === named && x.types.includes(d.type));
  if (p) d.preset = p.id;
  else if (d.type === 'wireguard') d.preset = 'custom';
  else {
    d.preset = 'other';
    d.otherProvider = provider;
  }
  return d;
}

const isOn = (v: string | undefined) => ['on', 'true', 'yes', '1'].includes((v ?? '').toLowerCase());

export const usesExact = (d: VpnDraft) => d.type === 'wireguard' && (d.preset === 'custom' || d.exact);
export const canAutoPort = (d: VpnDraft) =>
  presetOf(d).port === 'auto' || (d.preset === 'other' && AUTO_PORT.has(d.otherProvider));

export function applyConf(d: VpnDraft, c: WgConf) {
  d.type = 'wireguard';
  if (!presetOf(d).types.includes('wireguard')) d.preset = 'custom';
  Object.assign(d.env, {
    WIREGUARD_PRIVATE_KEY: c.privateKey, WIREGUARD_ADDRESSES: c.addresses, WIREGUARD_PUBLIC_KEY: c.publicKey,
    WIREGUARD_PRESHARED_KEY: c.presharedKey, WIREGUARD_ENDPOINT_IP: isIPv4(c.endpointHost) ? c.endpointHost : '',
    WIREGUARD_ENDPOINT_PORT: c.endpointPort, WIREGUARD_MTU: c.mtu,
  });
  // A file is for one server. An old extra key must not be mixed with it.
  if (!c.presharedKey) delete d.has.WIREGUARD_PRESHARED_KEY;
  d.exact = !!(c.publicKey && isIPv4(c.endpointHost)) || d.preset === 'custom';
}

export function buildVpn(d: VpnDraft): Record<string, string | null> {
  const p = presetOf(d);
  const out: Record<string, string | null> = { VPN_TYPE: d.type };
  const put = (k: string) => {
    const v = (d.env[k] ?? '').trim();
    // An empty secret means "keep the saved one".
    if (v || (isSecretKey(k) && d.has[k])) out[k] = v;
  };
  const exact = usesExact(d);
  const provider = p.id === 'other' ? d.otherProvider.trim() : p.provider;
  out.VPN_SERVICE_PROVIDER = exact ? 'custom' : provider;
  if (d.type === 'wireguard') {
    ['WIREGUARD_PRIVATE_KEY', 'WIREGUARD_ADDRESSES', 'WIREGUARD_PRESHARED_KEY', 'WIREGUARD_MTU'].forEach(put);
    if (exact) ['WIREGUARD_PUBLIC_KEY', 'WIREGUARD_ENDPOINT_IP', 'WIREGUARD_ENDPOINT_PORT'].forEach(put);
  } else {
    ['OPENVPN_USER', 'OPENVPN_PASSWORD'].forEach(put);
  }
  if (!exact) p.places.forEach(put);
  if (canAutoPort(d) && d.autoPort) {
    out.VPN_PORT_FORWARDING = 'on';
    if (exact) out.VPN_PORT_FORWARDING_PROVIDER = p.provider;
    else if (p.port === 'auto') out.PORT_FORWARD_ONLY = 'on';
  } else if (p.port === 'manual') {
    put('FIREWALL_VPN_INPUT_PORTS');
  }
  // Left out would mean "keep". null removes a saved secret that is no longer used.
  for (const k of d.stored) if (!(k in out)) out[k] = null;
  return out;
}

export function vpnProblems(d: VpnDraft): Record<string, string> {
  const bad: Record<string, string> = {};
  const v = (k: string) => (d.env[k] ?? '').trim();
  const need = (k: string, what: string) => {
    if (!v(k) && !d.has[k]) bad[k] = what;
  };
  if (d.type === 'wireguard') {
    need('WIREGUARD_PRIVATE_KEY', 'Paste the private key, or your WireGuard file.');
    if (v('WIREGUARD_PRIVATE_KEY') && !isWgKey(v('WIREGUARD_PRIVATE_KEY'))) bad.WIREGUARD_PRIVATE_KEY = 'A key is 44 characters and ends with “=”.';
    if (v('WIREGUARD_PRESHARED_KEY') && !isWgKey(v('WIREGUARD_PRESHARED_KEY'))) bad.WIREGUARD_PRESHARED_KEY = 'A key is 44 characters and ends with “=”.';
    need('WIREGUARD_ADDRESSES', 'Fill in the address, for example 10.2.0.2/32.');
    if (usesExact(d)) {
      need('WIREGUARD_PUBLIC_KEY', 'Fill in the server’s public key.');
      if (v('WIREGUARD_PUBLIC_KEY') && !isWgKey(v('WIREGUARD_PUBLIC_KEY'))) bad.WIREGUARD_PUBLIC_KEY = 'A key is 44 characters and ends with “=”.';
      if (!isIPv4(v('WIREGUARD_ENDPOINT_IP'))) bad.WIREGUARD_ENDPOINT_IP = 'Fill in a number address, for example 203.0.113.5.';
      if (!validPort(v('WIREGUARD_ENDPOINT_PORT'))) bad.WIREGUARD_ENDPOINT_PORT = 'A port is a number from 1 to 65535.';
    }
  } else {
    if (d.preset === 'other' && !d.otherProvider) bad.otherProvider = 'Pick your VPN company.';
    need('OPENVPN_USER', 'Fill in the VPN user name.');
    need('OPENVPN_PASSWORD', 'Fill in the VPN password.');
  }
  const ports = v('FIREWALL_VPN_INPUT_PORTS');
  if (ports && !ports.split(',').every((x) => validPort(x.trim()))) bad.FIREWALL_VPN_INPUT_PORTS = 'A port is a number from 1 to 65535.';
  return bad;
}

const validPort = (s: string) => /^\d{1,5}$/.test(s) && Number(s) >= 1 && Number(s) <= 65535;

/** "ProtonVPN, WireGuard, Switzerland" */
export function describeVpn(d: VpnDraft): string {
  const p = presetOf(d);
  const name = p.id === 'other' ? d.otherProvider || 'VPN' : p.id === 'custom' ? 'Own WireGuard' : p.label;
  const where = usesExact(d)
    ? d.env.WIREGUARD_ENDPOINT_IP
    : p.places.map((k) => d.env[k]).filter(Boolean).join(', ');
  return [name, d.type === 'wireguard' && p.id !== 'custom' ? 'WireGuard' : d.type === 'openvpn' ? 'OpenVPN' : '', where].filter(Boolean).join(', ');
}
