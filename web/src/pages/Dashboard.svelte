<script lang="ts">
  import { link } from '../lib/router.svelte';
  import { store } from '../lib/store.svelte';
  import { summary } from '../lib/words';
  import { speed } from '../lib/format';
  import Empty from '../ui/Empty.svelte';
  import Icon from '../ui/Icon.svelte';
  import Loading from '../ui/Loading.svelte';
  import Notice from '../ui/Notice.svelte';
  import SiloCard from './SiloCard.svelte';

  const o = $derived(store.overview);
  // Trouble first, then in the order they were made.
  const RANK: Record<string, number> = { blocked: 0, failed: 1 };
  const sorted = $derived([...(o?.silos ?? [])].sort((a, b) => (RANK[a.state.phase] ?? 2) - (RANK[b.state.phase] ?? 2)));
  const sum = $derived(summary(o?.silos ?? []));
  // The server puts the silo's name in front. Those also show on the silo's card.
  const own = $derived((o?.warnings ?? []).filter((w) => !o?.silos.some((e) => w.startsWith(e.silo.name + ': '))));
  const perSilo = $derived((o?.warnings ?? []).filter((w) => !own.includes(w)));
  const urgent = $derived(perSilo.filter((w) => /: (blocked by|something broke|it is set to use your home|the last pull-the-plug test failed)/.test(w)));
  const rest = $derived(perSilo.filter((w) => !urgent.includes(w)));
  const down = $derived(sorted.reduce((n, e) => n + e.state.down_speed, 0));
  const up = $derived(sorted.reduce((n, e) => n + e.state.up_speed, 0));
</script>

<div class="stack loose">
  <div class="row between">
    <div class="stack tight">
      <h1 tabindex="-1">{o ? sum.text : 'Silos'}</h1>
      {#if o?.silos.length}
        <p class="row soft num">
          <span class="row fig"><Icon name="down" size={16} /> {speed(down)} down</span>
          <span class="row fig"><Icon name="up" size={16} /> {speed(up)} up</span>
          <span>{o.home_ip ? 'Home address:' : 'Home address: not known yet'} {#if o.home_ip}<span class="mono">{o.home_ip}</span>{/if}</span>
        </p>
      {/if}
    </div>
    {#if o?.silos.length}<a class="btn" class:primary={o.silos.length === 0} href={link('new')}><Icon name="plus" size={16} />New silo</a>{/if}
  </div>

  {#if o && o.warnings.length}
    <section aria-label="Warnings" class="stack tight">
      {#each urgent as w (w)}<Notice tone="bad">{w}</Notice>{/each}
      {#each own as w (w)}
        <Notice tone="warn"><span>{w} {#if /two-step|settings/i.test(w)}<a href={link('settings')}>Open settings</a>{/if}</span></Notice>
      {/each}
      {#if rest.length}
        <details>
          <summary>{rest.length === 1 ? '1 reminder' : `${rest.length} reminders`} about single silos</summary>
          <ul class="stack tight">{#each rest as w (w)}<li>{w}</li>{/each}</ul>
        </details>
      {/if}
    </section>
  {/if}

  {#if !o}
    <Loading />
  {:else if !o.silos.length}
    <div class="card">
      <Empty icon="silo" title="Make your first silo">
        <p>A silo is a sealed box for one tracker account. It has its own internet address, torrent client and browser.</p>
        <p>If anything breaks, traffic stops. It never falls back to your home address.</p>
        <a class="btn primary" href={link('new')}><Icon name="plus" size={16} />New silo</a>
      </Empty>
    </div>
  {:else}
    <ul class="grid">
      {#each sorted as e (e.silo.slug)}<li><SiloCard {e} /></li>{/each}
    </ul>
  {/if}
</div>

<style>
  .grid {
    display: grid;
    grid-template-columns: repeat(auto-fill, minmax(min(100%, 21rem), 1fr));
    gap: 1rem;
  }
  .grid li {
    display: grid;
  }
  summary {
    cursor: pointer;
    font-weight: 600;
    padding: 0.35rem 0;
  }
  details ul {
    padding: 0.25rem 0 0.25rem 1.1rem;
    list-style: disc;
    display: block;
  }
  .fig {
    gap: 0.25rem;
  }
</style>
