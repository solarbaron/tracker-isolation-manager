import assert from 'node:assert/strict';
import { test } from 'node:test';
import { proxyUrl, readProxy } from '../src/lib/proxy.ts';
import { applyConf, buildVpn, choosePreset, newVpn, PRESETS, readVpn, vpnProblems } from '../src/lib/vpn.ts';

// Copied from internal/spec/spec.go (GluetunEnv).
const ALLOWED = new Set(
  ('VPN_SERVICE_PROVIDER VPN_TYPE WIREGUARD_PRIVATE_KEY WIREGUARD_ADDRESSES WIREGUARD_PRESHARED_KEY WIREGUARD_PUBLIC_KEY ' +
    'WIREGUARD_ENDPOINT_IP WIREGUARD_ENDPOINT_PORT WIREGUARD_MTU OPENVPN_USER OPENVPN_PASSWORD SERVER_COUNTRIES SERVER_REGIONS ' +
    'SERVER_CITIES SERVER_HOSTNAMES SERVER_NAMES PORT_FORWARD_ONLY VPN_PORT_FORWARDING VPN_PORT_FORWARDING_PROVIDER ' +
    'VPN_PORT_FORWARDING_USERNAME VPN_PORT_FORWARDING_PASSWORD FIREWALL_VPN_INPUT_PORTS').split(' '),
);
const KEY = 'a'.repeat(42) + 'A=';
const CONF = { privateKey: KEY, addresses: '10.2.0.2/32', publicKey: KEY, presharedKey: '', endpointHost: '203.0.113.5', endpointPort: '51820', mtu: '', notes: [] };

test('every choice only makes settings the server accepts', () => {
  for (const p of PRESETS) for (const type of p.types) for (const exact of [false, true]) {
    const d = newVpn();
    choosePreset(d, p.id);
    d.type = type;
    d.exact = exact;
    d.otherProvider = 'privatevpn';
    for (const k of Object.keys(d.env)) d.env[k] = '1';
    const out = buildVpn(d);
    for (const k of Object.keys(out)) assert.ok(ALLOWED.has(k), k);
    assert.equal(out.VPN_TYPE, type);
    assert.ok(out.VPN_SERVICE_PROVIDER);
  }
});

test('a Proton file pins one server and still asks for a port', () => {
  const d = newVpn();
  applyConf(d, CONF);
  assert.deepEqual(vpnProblems(d), {});
  const out = buildVpn(d);
  assert.equal(out.VPN_SERVICE_PROVIDER, 'custom');
  assert.equal(out.VPN_PORT_FORWARDING_PROVIDER, 'protonvpn');
  assert.equal(out.WIREGUARD_ENDPOINT_IP, '203.0.113.5');
  assert.equal(out.PORT_FORWARD_ONLY, undefined);
  assert.equal(readVpn(out as Record<string, string>, {}).preset, 'proton');
});

test('saved secrets stay, and are not asked for again', () => {
  const d = readVpn({ VPN_TYPE: 'openvpn', VPN_SERVICE_PROVIDER: 'private internet access', OPENVPN_USER: '', OPENVPN_PASSWORD: '', SERVER_REGIONS: 'Switzerland' }, { OPENVPN_USER: true, OPENVPN_PASSWORD: true });
  assert.equal(d.preset, 'pia');
  assert.deepEqual(vpnProblems(d), {});
  const out = buildVpn(d);
  assert.equal(out.OPENVPN_PASSWORD, '');
  assert.equal(out.SERVER_REGIONS, 'Switzerland');
});

test('a secret that is no longer used is removed', () => {
  const d = readVpn({ VPN_TYPE: 'wireguard', VPN_SERVICE_PROVIDER: 'custom', WIREGUARD_ADDRESSES: '10.0.0.2/32', WIREGUARD_ENDPOINT_IP: '203.0.113.5', WIREGUARD_ENDPOINT_PORT: '1', WIREGUARD_PRIVATE_KEY: '', WIREGUARD_PRESHARED_KEY: '', WIREGUARD_PUBLIC_KEY: '' }, { WIREGUARD_PRIVATE_KEY: true, WIREGUARD_PRESHARED_KEY: true, WIREGUARD_PUBLIC_KEY: true });
  assert.equal(buildVpn(d).WIREGUARD_PRESHARED_KEY, '');
  applyConf(d, CONF); // this file has no preshared key
  assert.equal(buildVpn(d).WIREGUARD_PRESHARED_KEY, null);
  assert.equal(buildVpn(d).WIREGUARD_PRIVATE_KEY, KEY);
});

test('what is missing is named', () => {
  assert.ok(vpnProblems(newVpn()).WIREGUARD_PRIVATE_KEY);
  const d = newVpn();
  choosePreset(d, 'custom');
  const bad = vpnProblems(d);
  for (const k of ['WIREGUARD_PRIVATE_KEY', 'WIREGUARD_ENDPOINT_IP', 'WIREGUARD_PUBLIC_KEY', 'WIREGUARD_ENDPOINT_PORT']) assert.ok(bad[k], k);
});

test('proxy addresses in every common form', () => {
  const want = { scheme: 'socks5', host: 'proxy.example', port: '1080', user: 'me', password: 'p:w' };
  assert.deepEqual(readProxy('socks5://me:p%3Aw@proxy.example:1080'), want);
  assert.deepEqual(readProxy('proxy.example:1080:me:p:w'), want);
  assert.deepEqual(readProxy('me:p:w@proxy.example:1080'), want);
  assert.equal(readProxy('http://proxy.example:8080/')?.scheme, 'http');
  for (const x of ['', 'proxy.example', 'https://proxy.example:1', 'proxy.example:99999']) assert.equal(readProxy(x), null, x);
  assert.equal(proxyUrl({ scheme: 'socks5', host: 'proxy.example', port: '1080', user: 'a@b', password: 'x/y' }), 'socks5://a%40b:x%2Fy@proxy.example:1080');
});
