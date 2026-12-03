// Everything the "Add tracker" form needs to think about, without the page.
import { covers } from './format.ts';
import type { Definition, Field } from './types.ts';

interface Owner {
  slug: string;
  name: string;
  domains: string[];
}

/** "" if it is not a web address. */
export function hostOf(url: string): string {
  try {
    return new URL(url).hostname.toLowerCase().replace(/\.$/, '');
  } catch {
    return '';
  }
}

export const inDomains = (host: string, domains: string[]) => domains.some((d) => covers(host, d));

/** Why this address can't be used for this silo. "" = it can. The server checks it again. */
export function urlProblem(url: string, silo: Owner, all: Owner[]): string {
  const host = hostOf(url);
  // Some programs read these signs differently, so none are taken.
  if (!host || !/^https?:\/\//i.test(url) || /[\s\\@]/.test(url)) return 'This is not a web address. It should look like https://tracker.example/.';
  if (!inDomains(host, silo.domains)) {
    const other = all.find((o) => o.slug !== silo.slug && inDomains(host, o.domains));
    return other ? `It belongs to the silo ${other.name}.` : 'It is not one of this silo’s website names.';
  }
  if (!/^https:/i.test(url)) return 'It is not secure: without https, others could read your login.';
  return '';
}

export const fits = (d: Definition, silo: Owner, all: Owner[]) => d.urls.some((u) => !urlProblem(u, silo, all));

/** Trackers that match the words. With no words: only those that fit the silo. */
export function findDefinitions(list: Definition[], text: string, silo: Owner, all: Owner[]): Definition[] {
  const words = text.toLowerCase().split(/\s+/).filter(Boolean);
  const good = new Set(list.filter((d) => fits(d, silo, all)));
  const out = words.length
    ? list.filter((d) => {
        const hay = [d.name, d.description, ...d.urls.map(hostOf)].join(' ').toLowerCase();
        return words.every((w) => hay.includes(w));
      })
    : [...good];
  const rank = (d: Definition) => (good.has(d) ? 0 : words.length && d.name.toLowerCase().startsWith(words[0]) ? 1 : 2);
  return out.sort((a, b) => rank(a) - rank(b) || a.name.localeCompare(b.name, undefined, { numeric: true }));
}

/** Prowlarr's help texts can hold HTML. They are only ever shown as plain text. */
export function plain(html: string): string {
  const NAMED: Record<string, string> = { amp: '&', lt: '<', gt: '>', quot: '"', apos: '’', nbsp: ' ' };
  return html
    .replace(/<(br|\/p|\/li|\/div|\/ol|\/ul)\b[^>]*>/gi, '\n')
    .replace(/<li\b[^>]*>/gi, '• ')
    .replace(/<\/?[a-z][^>]*>/gi, '')
    .replace(/&(#39|[a-z]+);/gi, (m, n) => (n === '#39' ? '’' : (NAMED[n.toLowerCase()] ?? m)))
    .replace(/[ \t]+/g, ' ')
    .replace(/ ?\n[\s]*/g, '\n')
    .trim();
}

// ---- the form ----

/** Text boxes hold text, switches hold true or false, and a list holds the place of the choice. */
export type Values = Record<string, string | boolean>;

// The address has its own choice, and the kind of tracker is already picked.
const OWN = new Set(['baseurl', 'definitionfile']);
const KINDS = new Set(['text', 'password', 'checkbox', 'select', 'number', 'info']);

export const isSecret = (f: Field) => f.secret || f.type === 'password';

/** The fields this page can show. What it can't show keeps Prowlarr's own value. */
export function shownFields(fields: Field[]): Field[] {
  const seen = new Set<string>();
  return fields.filter((f) => {
    const key = f.name.toLowerCase();
    if (!f.name || f.name === '__proto__' || seen.has(key) || OWN.has(key) || !KINDS.has(f.type)) return false;
    if (f.type === 'select' && !f.options.length) return false;
    if (f.value !== null && typeof f.value === 'object') return false;
    seen.add(key);
    return true;
  });
}

const place = (f: Field) => f.options.findIndex((o) => o.value === f.value || (f.value != null && String(o.value) === String(f.value)));

function startValue(f: Field): string | boolean {
  // A secret is never filled in, whatever the server says.
  if (isSecret(f)) return '';
  if (f.type === 'checkbox') return f.value === true || f.value === 'true';
  if (f.type === 'select') {
    const i = place(f);
    return i < 0 ? '' : String(i);
  }
  return f.value == null ? '' : String(f.value);
}

export function startValues(fields: Field[]): Values {
  return Object.fromEntries(shownFields(fields).map((f) => [f.name, startValue(f)]));
}

/** Only what the person changed is sent. The rest keeps Prowlarr's own value. */
export function readValues(fields: Field[], values: Values): { fields: Record<string, unknown>; bad: Record<string, string> } {
  const out: Record<string, unknown> = {};
  const bad: Record<string, string> = {};
  for (const f of shownFields(fields)) {
    const v = values[f.name];
    if (f.type === 'info' || v === undefined || v === startValue(f)) continue;
    if (isSecret(f)) {
      out[f.name] = String(v);
    } else if (f.type === 'number') {
      const t = String(v).trim().replace(',', '.');
      if (!t) out[f.name] = null;
      else if (/^-?\d+(\.\d+)?$/.test(t)) out[f.name] = Number(t);
      else bad[f.name] = 'Type a number.';
    } else if (f.type === 'select') {
      const o = v === '' ? undefined : f.options[Number(v)];
      if (o) out[f.name] = o.value;
    } else out[f.name] = v;
  }
  return { fields: out, bad };
}
