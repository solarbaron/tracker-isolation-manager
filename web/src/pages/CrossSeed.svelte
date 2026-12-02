<script lang="ts">
  import { api, message } from '../lib/api';
  import { ago, dateTime } from '../lib/format';
  import { poll } from '../lib/poll';
  import { store } from '../lib/store.svelte';
  import type { CrossResult, CrossSilo } from '../lib/types';
  import Empty from '../ui/Empty.svelte';
  import Loading from '../ui/Loading.svelte';
  import Notice from '../ui/Notice.svelte';
  import CrossCard from './CrossCard.svelte';

  let data = $state.raw<{ silos: CrossSilo[]; results: CrossResult[] } | null>(null);
  let error = $state('');
  async function load() {
    try {
      data = await api.cross();
      error = '';
    } catch (x) {
      error = message(x);
    }
  }
  $effect(() => poll(load));
</script>

<div class="stack loose">
  <div class="stack tight">
    <h1 tabindex="-1">Cross-seed</h1>
    <p>Seeds files you already have on a second tracker too. It costs no extra disk space. Each silo only searches its own tracker.</p>
  </div>
  {#if error}<Notice tone="bad">{error}</Notice>{/if}
  {#if !data}
    {#if !error}<Loading />{/if}
  {:else if !data.silos.length}
    <div class="card"><Empty icon="branch" title="No silos yet"><p>Make a silo first.</p></Empty></div>
  {:else}
    <Notice tone="info">Seeding the same files in several silos at the same moment can hint that they belong to one person. Keep the limits low.</Notice>
    <div class="grid">
      {#each data.silos as s (s.slug)}<CrossCard {s} entry={store.entry(s.slug)} onchange={load} />{/each}
    </div>
    <section class="card stack">
      <h2>Results</h2>
      {#if !data.results.length}
        <p class="soft">Nothing found yet.</p>
      {:else}
        <ul class="results">
          {#each data.results as r, i (r.at + r.name + i)}
            <li>
              <span class="break grow"><b>{r.name}</b><br /><span class="soft">{r.result}</span></span>
              <span class="soft small right">{store.name(r.slug)}<br /><time datetime={r.at} title={dateTime(r.at)}>{ago(r.at)}</time></span>
            </li>
          {/each}
        </ul>
      {/if}
    </section>
  {/if}
</div>

<style>
  .grid {
    display: grid;
    grid-template-columns: repeat(auto-fill, minmax(min(100%, 24rem), 1fr));
    gap: 1rem;
    align-items: start;
  }
  .results li {
    display: flex;
    gap: 1rem;
    justify-content: space-between;
    padding: 0.6rem 0;
    border-bottom: 1px solid var(--line);
  }
  .results li:last-child {
    border-bottom: 0;
  }
  .right {
    text-align: right;
    white-space: nowrap;
  }
</style>
