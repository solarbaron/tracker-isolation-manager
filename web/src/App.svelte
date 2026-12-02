<script lang="ts">
  import { tick } from 'svelte';
  import { poll } from './lib/poll';
  import { route } from './lib/router.svelte';
  import { store } from './lib/store.svelte';
  import { ago } from './lib/format';
  import Confirm from './ui/Confirm.svelte';
  import Loading from './ui/Loading.svelte';
  import Notice from './ui/Notice.svelte';
  import Toasts from './ui/Toasts.svelte';
  import Btn from './ui/Btn.svelte';
  import Nav from './Nav.svelte';
  import Connections from './pages/Connections.svelte';
  import CrossSeed from './pages/CrossSeed.svelte';
  import Dashboard from './pages/Dashboard.svelte';
  import Events from './pages/Events.svelte';
  import Login from './pages/Login.svelte';
  import Settings from './pages/Settings.svelte';
  import Setup from './pages/Setup.svelte';
  import Silo from './pages/Silo.svelte';
  import Wizard from './pages/Wizard.svelte';

  store.loadSession();

  const inside = $derived(!!store.session?.logged_in);
  $effect(() => {
    if (inside) return poll(store.refresh);
  });

  const page = $derived(route.parts[0] ?? '');
  const slug = $derived(route.parts[1] ?? '');
  const TITLES: Record<string, string> = { '': 'Silos', new: 'New silo', cross: 'Cross-seed', connections: 'Connections', events: 'Events', settings: 'Settings' };
  $effect(() => {
    const t = page === 'silo' ? store.name(slug) : TITLES[page];
    document.title = inside && t ? `${t} · TIM` : 'TIM';
  });

  // Tell screen readers about the new page by moving to its heading.
  let seen = '';
  $effect(() => {
    const now = page + '/' + (page === 'silo' ? slug : '');
    if (seen && seen !== now) tick().then(() => document.querySelector<HTMLElement>('main h1')?.focus({ preventScroll: true }));
    seen = now;
  });
</script>

{#if !store.session}
  <main class="alone">
    {#if store.trouble}
      <Notice tone="bad" title="No connection" live>{store.trouble}</Notice>
      <Btn kind="primary" icon="refresh" onclick={() => store.loadSession()}>Try again</Btn>
    {:else}<Loading />{/if}
  </main>
{:else if !store.session.set_up}
  <Setup />
{:else if !store.session.logged_in}
  <Login />
{:else}
  <a class="skip" href="#main" onclick={(e) => { e.preventDefault(); document.getElementById('main')?.focus(); }}>Skip the menu</a>
  <div class="shell">
    <Nav {page} {slug} />
    <main id="main" tabindex="-1">
      {#if store.trouble}
        <div class="trouble">
          <Notice tone="bad" title="What you see may be old" live>{store.trouble} {store.lastGood ? `Last update: ${ago(new Date(store.lastGood).toISOString())}.` : ''}</Notice>
        </div>
      {/if}
      {#if page === 'silo'}
        {#key slug}<Silo {slug} tab={route.parts[2] ?? ''} />{/key}
      {:else if page === 'new'}<Wizard />
      {:else if page === 'cross'}<CrossSeed />
      {:else if page === 'connections'}<Connections />
      {:else if page === 'events'}<Events />
      {:else if page === 'settings'}<Settings />
      {:else}<Dashboard />{/if}
    </main>
  </div>
{/if}
<Confirm />
<Toasts />

<style>
  .alone {
    max-width: 26rem;
    margin: 20vh auto 0;
    padding: 1rem;
    display: flex;
    flex-direction: column;
    gap: 1rem;
  }
  .shell {
    display: grid;
    grid-template-columns: 15rem minmax(0, 1fr);
    min-height: 100dvh;
  }
  main#main {
    width: 100%;
    max-width: 78rem;
    padding: 2rem 2.25rem 4rem;
    outline: none;
  }
  .trouble {
    margin-bottom: 1rem;
  }
  .skip {
    position: absolute;
    left: -999px;
    top: 0.5rem;
    z-index: 60;
    padding: 0.6rem 1rem;
    background: var(--surface);
  }
  .skip:focus {
    left: 0.5rem;
  }
  @media (max-width: 860px) {
    .shell {
      display: block;
    }
    main#main {
      padding: 1rem 1rem calc(6rem + env(safe-area-inset-bottom));
    }
  }
</style>
