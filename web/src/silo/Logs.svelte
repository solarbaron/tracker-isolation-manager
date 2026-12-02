<script lang="ts">
  import { tick } from 'svelte';
  import { api, message } from '../lib/api';
  import { copy } from '../lib/copy';
  import { poll } from '../lib/poll';
  import { said } from '../lib/store.svelte';
  import { PARTS } from '../lib/words';
  import Btn from '../ui/Btn.svelte';
  import Notice from '../ui/Notice.svelte';
  import Pick from '../ui/Pick.svelte';

  let { slug }: { slug: string } = $props();
  let part = $state('vpn');
  let text = $state<string | null>(null);
  let error = $state('');
  let box = $state<HTMLElement>();

  async function load() {
    const want = part;
    try {
      const t = await api.logs(slug, want);
      if (want !== part) return;
      const end = !box || box.scrollHeight - box.scrollTop - box.clientHeight < 40;
      text = t;
      error = '';
      // Follow new lines, unless the person scrolled up to read.
      if (end) tick().then(() => box && (box.scrollTop = box.scrollHeight));
    } catch (x) {
      if (want === part) error = message(x);
    }
  }
  $effect(() => {
    void part;
    text = null;
    return poll(load);
  });
</script>

<div class="stack">
  <div class="row bar">
    <Pick label="Show the log of" bind:value={part} options={PARTS.map(([k, n]) => [k, n])} />
    <Btn icon="copy" disabled={!text} onclick={async () => { if (await copy(text ?? '')) said('Log copied'); }}>Copy</Btn>
  </div>
  <p class="soft small">For finding problems. Passwords and keys are blanked out.</p>
  {#if error}<Notice tone="bad">{error}</Notice>{/if}
  <!-- svelte-ignore a11y_no_noninteractive_tabindex (a scrolling box must be reachable by keyboard) -->
  <pre bind:this={box} tabindex="0" aria-label="Log">{text === null ? 'Loading…' : text || 'The log is empty.'}</pre>
</div>

<style>
  .bar {
    align-items: flex-end;
  }
  pre {
    margin: 0;
    height: min(60dvh, 40rem);
    overflow: auto;
    padding: 1rem;
    border: 1px solid var(--line);
    border-radius: var(--r);
    background: var(--sunk);
    font: 0.8125rem/1.6 var(--mono);
    white-space: pre-wrap;
    overflow-wrap: anywhere;
  }
</style>
