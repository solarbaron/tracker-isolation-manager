import assert from 'node:assert/strict';
import { test } from 'node:test';
import { isIPv4, parseWgConf } from '../src/lib/wgconf.ts';

// Made-up keys with the right shape.
const PRIV = 'a'.repeat(42) + 'A=';
const PUB = 'b'.repeat(42) + 'A=';
const PSK = 'c'.repeat(42) + 'A=';
const conf = (peer = '', iface = '') => `[Interface]\nPrivateKey = ${PRIV}\nAddress = 10.2.0.2/32\n${iface}\n[Peer]\nPublicKey = ${PUB}\nAllowedIPs = 0.0.0.0/0\nEndpoint = 203.0.113.5:51820\n${peer}`;

function good(text: string) {
  const r = parseWgConf(text);
  assert.ok(r.ok, r.ok ? '' : r.error);
  return r.conf;
}
function bad(text: string): string {
  const r = parseWgConf(text);
  assert.ok(!r.ok);
  return r.error;
}

test('reads a normal file', () => {
  const c = good(conf(`PresharedKey = ${PSK}`, 'MTU = 1320\nDNS = 10.2.0.1'));
  assert.deepEqual(c, { privateKey: PRIV, addresses: '10.2.0.2/32', publicKey: PUB, presharedKey: PSK, endpointHost: '203.0.113.5', endpointPort: '51820', mtu: '1320', notes: [] });
});

test('does not care about case, spaces, comments, Windows line ends or a BOM', () => {
  const c = good('﻿# my server\r\n[INTERFACE]\r\nprivatekey=' + PRIV + '   # secret\r\n  Address=10.0.0.2\r\n[peer]\r\nPUBLICKEY = ' + PUB + '\r\nendpoint=198.51.100.7:1637\r\n');
  assert.equal(c.privateKey, PRIV);
  assert.equal(c.addresses, '10.0.0.2/32');
  assert.equal(c.endpointPort, '1637');
});

test('leaves IPv6 out and says so', () => {
  const c = good(conf().replace('10.2.0.2/32', '10.2.0.2/32, fd00::2/128'));
  assert.equal(c.addresses, '10.2.0.2/32');
  assert.match(c.notes.join(' '), /IPv6/);
  const v6 = good(conf().replace('203.0.113.5:51820', '[2001:db8::5]:51820'));
  assert.equal(v6.endpointHost, '2001:db8::5');
  assert.match(v6.notes.join(' '), /IPv4/);
});

test('explains a server that has a name instead of a number', () => {
  const c = good(conf().replace('203.0.113.5', 'nl1.vpn.example'));
  assert.equal(c.endpointHost, 'nl1.vpn.example');
  assert.match(c.notes[0], /nl1\.vpn\.example/);
});

test('uses only the first peer', () => {
  const c = good(conf() + `\n[Peer]\nPublicKey = ${PSK}\nEndpoint = 192.0.2.1:1\n`);
  assert.equal(c.publicKey, PUB);
  assert.equal(c.endpointHost, '203.0.113.5');
  assert.equal(c.notes.length, 1);
});

test('refuses broken files with a clear reason', () => {
  assert.match(bad('hello'), /does not look like/);
  assert.match(bad('[Interface]\nAddress = 10.0.0.2/32'), /PrivateKey/);
  assert.match(bad(conf().replace(PRIV, 'short=')), /not complete/);
  assert.match(bad(conf().replace('10.2.0.2/32', 'fd00::2/128')), /IPv4 Address/);
  assert.match(bad(conf().replace('10.2.0.2/32', '10.2.0.999/32')), /IPv4 Address/);
  assert.match(bad(conf().replace(':51820', ':99999')), /Endpoint/);
  assert.match(bad('x'.repeat(70_000)), /too big/);
});

test('isIPv4', () => {
  assert.ok(isIPv4('203.0.113.5'));
  for (const x of ['', '1.2.3', '1.2.3.256', '1.2.3.4/32', 'a.b.c.d']) assert.ok(!isIPv4(x), x);
});
