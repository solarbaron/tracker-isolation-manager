// Speed limits are typed in MB/s and stored in KiB/s, which is what the server keeps.

/** The highest limit the server takes (core.MaxLimit). */
export const MAX_KIB = 2_097_151;
const KIB_PER_MB = 1_000_000 / 1024;

/** What stands in the box. Empty = no limit. */
export function limitText(kib: number): string {
  if (!(kib > 0)) return '';
  const mb = kib / KIB_PER_MB;
  // A very small limit must not look like "0", which means no limit.
  return String(Number(mb.toFixed(mb < 0.1 ? 3 : 1)));
}

/** "limit 2.5 MB/s", or nothing. */
export const limitWords = (kib: number) => (kib > 0 ? `limit ${limitText(kib)} MB/s` : '');

/** Reads the box. Both 2.5 and 2,5 are fine; 1,000 is not, as it could mean two things. */
export function readLimit(text: string, stored = 0): { kib: number; error: string } {
  const t = text.trim();
  // Not changed: rounding must not change what is stored.
  if (t === limitText(stored)) return { kib: stored, error: '' };
  if (!t) return { kib: 0, error: '' };
  if (!/^(0[.,]\d{1,3}|\d{1,5}([.,]\d{1,2})?)$/.test(t)) return { kib: 0, error: 'Type a number like 2.5, or leave it empty.' };
  const mb = Number(t.replace(',', '.'));
  if (mb === 0) return { kib: 0, error: '' };
  const kib = Math.max(1, Math.round(mb * KIB_PER_MB));
  if (kib > MAX_KIB) return { kib: 0, error: `The highest limit is ${Math.floor(MAX_KIB / KIB_PER_MB)} MB/s.` };
  return { kib, error: '' };
}
