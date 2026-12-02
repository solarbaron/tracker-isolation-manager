<script lang="ts">
  import { api, message } from '../lib/api';
  import { store } from '../lib/store.svelte';
  import type { Entry } from '../lib/types';
  import Btn from '../ui/Btn.svelte';
  import CheckList from '../ui/CheckList.svelte';
  import Notice from '../ui/Notice.svelte';

  let { e, primary = false }: { e: Entry; primary?: boolean } = $props();
  const p = $derived(e.state.plug_test);
  let running = $state(false);
  let error = $state('');

  async function run() {
    running = true;
    error = '';
    try {
      const plug_test = await api.plugTest(e.silo.slug);
      if (plug_test) store.putState({ ...(store.entry(e.silo.slug)?.state ?? e.state), plug_test });
    } catch (x) {
      error = message(x);
    } finally {
      running = false;
      store.refresh();
    }
  }
</script>

<div class="stack" aria-busy={running}>
  {#if running}
    <Notice tone="busy" live>Testing. This can take a few minutes. You can keep this page open and do something else.</Notice>
  {:else if p}
    {#if p.ok}
      <Notice tone="ok" title="Passed">Nothing got out while the plug was pulled.</Notice>
    {:else}
      <Notice tone="bad" title="Failed">Something could get out, or the test could not finish. Keep this silo stopped until you know why.</Notice>
    {/if}
    {#if p.details.length}<CheckList checks={p.details} />{/if}
  {/if}
  {#if error}<Notice tone="warn" live>{error}</Notice>{/if}
  <div><Btn icon="plug" kind={primary ? 'primary' : ''} busy={running} disabled={e.state.phase !== 'running' && e.state.phase !== 'blocked'} onclick={run}>{p ? 'Run plug test again' : 'Run plug test'}</Btn></div>
  {#if e.state.phase === 'stopped' && !running}<p class="soft small">Start the silo first.</p>{/if}
</div>
