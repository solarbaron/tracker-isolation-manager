const UNITS = ['B', 'KB', 'MB', 'GB', 'TB', 'PB'];

export function bytes(n: number): string {
  if (!Number.isFinite(n) || n <= 0) return '0 B';
  let i = 0;
  while (n >= 1000 && i < UNITS.length - 1) {
    n /= 1000;
    i++;
  }
  // 999.96 would print as "1000.0"; move to the next unit instead.
  if (n >= 999.5 && i > 0 && i < UNITS.length - 1) {
    n /= 1000;
    i++;
  }
  return `${i === 0 || n >= 100 ? Math.round(n) : n.toFixed(1)} ${UNITS[i]}`;
}

export const speed = (n: number) => `${bytes(n)}/s`;

export function ratio(n: number): string {
  if (!Number.isFinite(n) || n < 0) return '∞';
  return n >= 100 ? String(Math.round(n)) : n.toFixed(2);
}

export function percent(p: number): string {
  if (p >= 1) return '100%';
  // Never round up to 100% while something is missing.
  return `${Math.floor(Math.max(0, p) * 1000) / 10}%`;
}

const plural = (n: number, word: string) => `${n} ${word}${n === 1 ? '' : 's'}`;
export { plural };

/** "3 days", "5 hours", "12 minutes" */
export function duration(secs: number): string {
  secs = Math.max(0, Math.floor(secs));
  if (secs < 60) return plural(secs, 'second');
  if (secs < 3600) return plural(Math.floor(secs / 60), 'minute');
  if (secs < 2 * 86400) return plural(Math.floor(secs / 3600), 'hour');
  return plural(Math.floor(secs / 86400), 'day');
}

/** Go writes "no time" as the year 1. */
export function parseTime(s: string | null | undefined): Date | null {
  if (!s) return null;
  const d = new Date(s);
  return Number.isNaN(d.getTime()) || d.getUTCFullYear() < 1971 ? null : d;
}

export function ago(s: string | null | undefined, now = Date.now()): string {
  const d = parseTime(s);
  if (!d) return 'never';
  const secs = (now - d.getTime()) / 1000;
  if (secs < -60) return `in ${duration(-secs)}`;
  if (secs < 45) return 'just now';
  return `${duration(secs)} ago`;
}

export function dateTime(s: string | null | undefined): string {
  const d = parseTime(s);
  return d ? d.toLocaleString(undefined, { dateStyle: 'medium', timeStyle: 'short' }) : 'never';
}

export function date(s: string | null | undefined): string {
  const d = parseTime(s);
  return d ? d.toLocaleDateString(undefined, { dateStyle: 'medium' }) : '';
}

const pad = (n: number) => String(n).padStart(2, '0');

/** Value for <input type="date">, in local time. */
export function toDateInput(s: string | null | undefined): string {
  const d = parseTime(s);
  return d ? `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}` : '';
}

/** Noon local time, so the day stays the same in every time zone nearby. */
export function fromDateInput(v: string): string | null {
  if (!/^\d{4}-\d{2}-\d{2}$/.test(v)) return null;
  const d = new Date(`${v}T12:00:00`);
  return Number.isNaN(d.getTime()) ? null : d.toISOString();
}

/** Whole days from now until s; negative when it is in the past. */
export function daysUntil(s: string | null | undefined, now = Date.now()): number | null {
  const d = parseTime(s);
  return d ? Math.ceil((d.getTime() - now) / 86400_000) : null;
}

export function slugify(name: string): string {
  let s = name
    .normalize('NFKD')
    .toLowerCase()
    .replace(/[̀-ͯ]/g, '')
    .replace(/[^a-z0-9]+/g, '-')
    .replace(/^[^a-z]+/, '')
    .slice(0, 30)
    .replace(/-+$/, '');
  return s.length < 2 ? '' : s;
}

export const validSlug = (s: string) => /^[a-z][a-z0-9-]{1,29}$/.test(s) && !s.endsWith('-');

/** Accepts "https://Example.org/login" and gives "example.org". */
export function cleanDomain(raw: string): string {
  return raw
    .trim()
    .toLowerCase()
    .replace(/^[a-z]+:\/\//, '')
    .replace(/[/?#].*$/, '')
    .replace(/^.*@/, '')
    .replace(/:\d+$/, '')
    .replace(/^\*\./, '')
    .replace(/^www\./, '')
    .replace(/\.$/, '');
}

export const validDomain = (d: string) =>
  d.length <= 253 && /^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$/.test(d);

export const splitDomains = (text: string) => [...new Set(text.split(/[\s,;]+/).map(cleanDomain).filter(Boolean))];

export const covers = (host: string, d: string) => host === d || host.endsWith('.' + d);

/** The first name both lists could reach, or null. Same rule as the server. */
export function domainOverlap(a: string[], b: string[]): string | null {
  for (const x of a) for (const y of b) {
    if (covers(x, y)) return x;
    if (covers(y, x)) return y;
  }
  return null;
}
