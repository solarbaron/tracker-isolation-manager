import { untrack } from 'svelte';

/** Runs f now and then every few seconds, but only while the page is visible. */
export function poll(f: () => Promise<unknown>, ms = 5000): () => void {
  let timer: ReturnType<typeof setTimeout> | undefined;
  let over = false;
  let busy = false;
  const tick = async () => {
    clearTimeout(timer);
    if (over || busy || document.hidden) return;
    busy = true;
    try {
      await untrack(f);
    } catch {
      // The caller shows its own errors.
    }
    busy = false;
    if (!over) timer = setTimeout(tick, ms);
  };
  const woke = () => {
    if (!document.hidden) tick();
  };
  document.addEventListener('visibilitychange', woke);
  tick();
  return () => {
    over = true;
    clearTimeout(timer);
    document.removeEventListener('visibilitychange', woke);
  };
}
