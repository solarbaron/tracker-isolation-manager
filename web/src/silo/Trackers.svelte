<script lang="ts">
  import { api, message } from '../lib/api';
  import { poll } from '../lib/poll';
  import { link } from '../lib/router.svelte';
  import { store } from '../lib/store.svelte';
  import type { Entry, Tracker } from '../lib/types';
  import Btn from '../ui/Btn.svelte';
  import Loading from '../ui/Loading.svelte';
  import Notice from '../ui/Notice.svelte';
  import AddTracker from './AddTracker.svelte';
  import TrackerRow from './TrackerRow.svelte';

  let { e }: { e: Entry } = $props();
  const slug = $derived(e.silo.slug);

  let all = $state.raw<Tracker[] | null>(null);
  let trouble = $state('');
  let adding = $state(false);

  async function load() {
    try {
      all = await api.trackers();
      trouble = '';
    } catch (x) {
      trouble = message(x);
    }
  }
  // TIM may turn a tracker on by itself once the silo runs.
  $effect(() => poll(load, 15_000));

  const mine = $derived((all ?? []).filter((t) => t.slug === slug || e.silo.indexers.includes(t.id)));

  function put(id: number, t: Tracker | null) {
    all = (all ?? []).flatMap((x) => (x.id !== id ? [x] : t ? [t] : []));
  }
  async function added() {
    await Promise.all([load(), store.refresh()]);
  }
</script>

<div class="stack loose">
  <section class="card stack">
    <div class="row between">
      <div>
        <h2>Tracker in Prowlarr</h2>
        <p class="soft">Sonarr, Radarr and Lidarr search it through Prowlarr. That always uses this silo’s own way out.</p>
      </div>
      {#if !adding}<Btn small kind={all && !mine.length ? 'primary' : ''} icon="plus" onclick={() => (adding = true)}>Add tracker</Btn>{/if}
    </div>
    {#if trouble}<Notice tone="warn"><p>{trouble}</p><p>Look at <a href={link('connections')}>Connections</a> to see if Prowlarr works.</p></Notice>{/if}
    {#if !all}
      {#if !trouble}<Loading text="Asking Prowlarr…" />{/if}
    {:else if !mine.length}
      <p>This silo has no tracker in Prowlarr yet, so nothing is searched here.</p>
    {:else}
      <ul>
        {#each mine as t (t.id)}<TrackerRow {t} {e} onchange={(n) => put(t.id, n)} />{/each}
      </ul>
    {/if}
  </section>
  {#if adding}
    <section class="card stack loose"><AddTracker {e} onadded={added} onclose={() => (adding = false)} /></section>
  {/if}
</div>
