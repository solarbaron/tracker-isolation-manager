import assert from 'node:assert/strict';
import { test } from 'node:test';
import * as t from '../src/lib/trackers.ts';
import type { Definition, Field } from '../src/lib/types.ts';

const A = { slug: 'a', name: 'Tracker A', domains: ['tracker-a.example', 'a-announce.example'] };
const B = { slug: 'b', name: 'Tracker B', domains: ['tracker-b.example'] };
const why = (u: string) => t.urlProblem(u, A, [A, B]);

test('only an address of the silo can be used', () => {
  for (const u of ['https://tracker-a.example/', 'https://www.tracker-a.example', 'HTTPS://Tracker-A.example./', 'https://tracker-a.example:8443/x', 'https://a-announce.example/']) assert.equal(why(u), '', u);
});

test('the page says why another address can’t be used', () => {
  assert.match(why('https://tracker-b.example/'), /belongs to the silo Tracker B/);
  assert.match(why('https://elsewhere.example/'), /not one of this silo’s website names/);
  assert.match(why('http://tracker-a.example/'), /not secure/);
  // A name that only looks like it.
  for (const u of ['https://mytracker-a.example/', 'https://tracker-a.example.evil.example/', 'https://example/', 'https://203.0.113.5/']) assert.match(why(u), /not one of/, u);
  for (const u of ['', 'tracker-a.example', 'https://', 'ftp://tracker-a.example/', 'javascript:alert(1)', 'https://user:pass@tracker-a.example/', 'https://evil.example\\@tracker-a.example/', 'https://tracker-a.example/ x', 'https:tracker-a.example/']) assert.match(why(u), /not a web address/, u);
});

test('another silo’s address is never possible, not even over http', () => assert.match(why('http://tracker-b.example/'), /Tracker B/));

const def = (id: string, name: string, ...urls: string[]): Definition => ({ id, name, privacy: 'private', language: 'en', description: '', urls });
const DEFS = [def('z', 'Zed', 'https://zed.example/'), def('b', 'Tracker B', 'https://tracker-b.example/'), def('a', 'Tracker A', 'https://old.example/', 'https://tracker-a.example/'), def('h', 'Also A', 'http://tracker-a.example/')];
const find = (text: string) => t.findDefinitions(DEFS, text, A, [A, B]).map((d) => d.id);

test('searching', () => {
  assert.deepEqual(find(''), ['a'], 'without words: what fits the silo');
  assert.deepEqual(find('tracker'), ['a', 'b', 'h'], 'what fits comes first');
  assert.deepEqual(find('ZED example'), ['z']);
  assert.deepEqual(find('nothing like it'), []);
  assert.equal(DEFS[0].id, 'z', 'the list itself is not sorted');
});

const field = (name: string, type: string, over: Partial<Field> = {}): Field => ({ name, label: name, help: '', type, advanced: false, secret: false, value: null, options: [], ...over });
const FIELDS = [
  field('baseUrl', 'select', { value: 'x', options: [{ value: 'x', name: 'x' }] }),
  field('definitionFile', 'text', { value: 'a' }),
  field('username', 'text'),
  field('password', 'password', { value: '********' }),
  field('cookie', 'text', { secret: true, value: 'old-secret' }),
  field('free', 'checkbox', { value: true }),
  field('sort', 'select', { value: 5, options: [{ value: 4, name: 'time' }, { value: 5, name: 'size' }, { value: 'seeders', name: 'seeders' }] }),
  field('empty', 'select'),
  field('ratio', 'number', { value: 1.5, advanced: true }),
  field('info', 'info', { value: '<b>hi</b>' }),
  field('tags', 'tagSelect', { value: [1] }),
  field('list', 'text', { value: [1, 2] }),
  field('__proto__', 'text'),
  field('', 'text'),
  field('2facode', 'text', { secret: true }),
  field('username', 'text'),
];

test('fields the page must not or can’t show are left out', () => {
  assert.deepEqual(t.shownFields(FIELDS).map((f) => f.name), ['username', 'password', 'cookie', 'free', 'sort', 'ratio', 'info', '2facode']);
});

test('a secret is never filled in', () => {
  const v = t.startValues(FIELDS);
  assert.equal(v.password, '');
  assert.equal(v.cookie, '');
  assert.deepEqual([v.username, v.free, v.sort, v.ratio], ['', true, '1', '1.5']);
});

test('only changes are sent, in the kind Prowlarr wants', () => {
  const start = t.startValues(FIELDS);
  assert.deepEqual(t.readValues(FIELDS, start), { fields: {}, bad: {} });
  const r = t.readValues(FIELDS, { ...start, username: 'me', password: ' pass word ', free: false, sort: '2', ratio: '2,25' });
  assert.deepEqual(r, { fields: { username: 'me', password: ' pass word ', free: false, sort: 'seeders', ratio: 2.25 }, bad: {} });
  assert.deepEqual(t.readValues(FIELDS, { ...start, sort: '0' }).fields, { sort: 4 }, 'a number stays a number');
  assert.deepEqual(t.readValues(FIELDS, { ...start, ratio: '' }).fields, { ratio: null });
});

test('a bad number is refused', () => {
  const r = t.readValues(FIELDS, { ...t.startValues(FIELDS), ratio: 'many' });
  assert.deepEqual(r, { fields: {}, bad: { ratio: 'Type a number.' } });
});

test('a value that was never asked for is not sent', () => {
  const r = t.readValues(FIELDS, { ...t.startValues(FIELDS), baseUrl: 'https://evil.example/', tags: 'x', more: 'x' });
  assert.deepEqual(r.fields, {});
});

test('a list with no choice yet', () => {
  const f = [field('kind', 'select', { value: 9, options: [{ value: 1, name: 'one' }] })];
  assert.equal(t.startValues(f).kind, '');
  assert.deepEqual(t.readValues(f, { kind: '' }).fields, {});
  assert.deepEqual(t.readValues(f, { kind: '0' }).fields, { kind: 1 });
});

test('help texts become plain text', () => {
  assert.equal(t.plain('Hi <b>you</b><br>next&nbsp;line'), 'Hi you\nnext line');
  assert.equal(t.plain('<ol><li>One</li><li>Two &amp; <a href="https://x.example">three</a></li></ol>'), '• One\n• Two & three');
  assert.equal(t.plain('<img src=x onerror=alert(1)>safe'), 'safe');
  assert.equal(t.plain('1 < 2 &unknown; &quot;x&quot;'), '1 < 2 &unknown; "x"');
});
