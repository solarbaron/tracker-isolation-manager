/** navigator.clipboard only exists on https and localhost; TIM often runs on plain http at home. */
export async function copy(text: string): Promise<boolean> {
  try {
    if (navigator.clipboard && window.isSecureContext) {
      await navigator.clipboard.writeText(text);
      return true;
    }
  } catch {
    // Try the old way.
  }
  const back = document.activeElement as HTMLElement | null;
  const t = document.createElement('textarea');
  t.value = text;
  t.className = 'offscreen';
  t.setAttribute('readonly', '');
  // Inside an open dialog, everything outside it can't be selected.
  (document.querySelector('dialog[open]') ?? document.body).append(t);
  t.select();
  let ok = false;
  try {
    ok = document.execCommand('copy');
  } catch {
    ok = false;
  }
  t.remove();
  back?.focus();
  return ok;
}
