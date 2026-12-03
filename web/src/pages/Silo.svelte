<script lang="ts">
  import { api } from '../lib/api';
  import { link } from '../lib/router.svelte';
  import { store } from '../lib/store.svelte';
  import { phaseOf } from '../lib/words';
  import Btn from '../ui/Btn.svelte';
  import Empty from '../ui/Empty.svelte';
  import Loading from '../ui/Loading.svelte';
  import Phase from '../ui/Phase.svelte';
  import Browser from '../silo/Browser.svelte';
  import Connect from '../silo/Connect.svelte';
  import Edit from '../silo/Edit.svelte';
  import Logs from '../silo/Logs.svelte';
  import Overview from '../silo/Overview.svelte';
  import RulesCard from '../silo/RulesCard.svelte';
  import Torrents from '../silo/Torrents.svelte';
  import Trackers from '../silo/Trackers.svelte';

  let { slug, tab }: { slug: string; tab: string } = $props();
  const e = $derived(store.entry(slug));

  const TABS: [string, string][] = [
    ['', 'Overview'],
    ['torrents', 'Torrents'],
    ['browser', 'Browser'],
    ['tracker', 'Tracker'],
    ['rules', 'Rules'],
    ['settings', 'Settings'],
    ['connect', 'Connect'],
    ['logs', 'Logs'],
  ];

  // On a phone the open tab may start outside the screen.
  function show(a: HTMLAnchorElement) {
    if (a.getAttribute('aria-current')) a.closest('nav')?.scrollTo({ left: a.offsetLeft - 60 });
  }
</script>

{#if !e}
  {#if store.overview}
    <Empty icon="search" title="There is no silo called “{slug}”"><a class="btn" href={link()}>All silos</a></Empty>
  {:else}<Loading />{/if}
{:else}
  <div class="stack">
    <div class="row between head">
      <div>
        <div class="row"><h1 tabindex="-1">{e.silo.name}</h1><Phase phase={e.state.phase} /></div>
        <p class="soft">{phaseOf(e.state.phase).help}</p>
      </div>
      {#if e.state.phase === 'stopped'}
        <Btn kind="primary" icon="play" onclick={async () => store.putState(await api.act(slug, 'start'))}>Start silo</Btn>
      {:else}
        <Btn icon="square" onclick={async () => store.putState(await api.act(slug, 'stop'))}>Stop silo</Btn>
      {/if}
    </div>

    <nav class="tabs" aria-label="Parts of this silo">
      <ul>
        {#each TABS as [t, text] (t)}
          <li><a href={link('silo', slug, t)} aria-current={tab === t ? 'page' : undefined} {@attach show}>{text}</a></li>
        {/each}
      </ul>
    </nav>

    {#if tab === 'torrents'}<Torrents {e} />
    {:else if tab === 'browser'}<Browser {e} />
    {:else if tab === 'tracker'}<Trackers {e} />
    {:else if tab === 'rules'}<RulesCard {e} />
    {:else if tab === 'settings'}<Edit {e} />
    {:else if tab === 'connect'}<Connect {slug} />
    {:else if tab === 'logs'}<Logs {slug} />
    {:else}<Overview {e} />{/if}
  </div>
{/if}

<style>
  .head {
    align-items: flex-start;
  }
  .tabs {
    position: relative;
    border-bottom: 1px solid var(--line2);
    overflow-x: auto;
    scrollbar-width: none;
  }
  .tabs ul {
    display: flex;
    gap: 0.25rem;
  }
  .tabs a {
    display: block;
    padding: 0.6rem 0.8rem;
    border-bottom: 3px solid transparent;
    color: var(--ink2);
    font-weight: 600;
    text-decoration: none;
    white-space: nowrap;
  }
  .tabs a:hover {
    color: var(--ink);
  }
  .tabs a[aria-current] {
    color: var(--accent);
    border-color: var(--accent);
  }
  .tabs a:focus-visible {
    outline-offset: -3px;
  }
</style>
