<script lang="ts">
  import { api } from './lib/api';
  import { link } from './lib/router.svelte';
  import { ask, said, store } from './lib/store.svelte';
  import { phaseOf } from './lib/words';
  import Btn from './ui/Btn.svelte';
  import Icon from './ui/Icon.svelte';

  let { page, slug }: { page: string; slug: string } = $props();

  const LINKS: [string, string, string][] = [
    ['', 'Silos', 'silo'],
    ['cross', 'Cross-seed', 'branch'],
    ['connections', 'Connections', 'link'],
    ['events', 'Events', 'list'],
    ['settings', 'Settings', 'gear'],
  ];
  const here = (p: string) => (p === page || (p === '' && (page === 'silo' || page === 'new')) ? 'page' : undefined);
  const silos = $derived(store.overview?.silos ?? []);

  async function stopAll() {
    const yes = await ask({
      title: 'Stop everything?',
      text: ['All silos stop: torrents, browsers and VPNs. Nothing goes out any more.', 'No files are deleted. You can start each silo again later.'],
      yes: 'Stop everything',
      no: 'Keep running',
      danger: true,
    });
    if (!yes) return;
    await api.stopAll();
    said('Everything is being stopped');
    await store.refresh();
  }
</script>

<header>
  <a class="brand" href={link()} aria-label="TIM, all silos">
    <svg viewBox="0 0 32 32" width="30" height="30" aria-hidden="true"><path class="b1" d="M5 14a11 11 0 0 1 22 0v13a2 2 0 0 1-2 2H7a2 2 0 0 1-2-2z" /><path class="b2" d="M5 16.500h22M5 22.500h22" /></svg>
    <span>TIM</span>
  </a>

  <nav aria-label="Main menu">
    <ul>
      {#each LINKS as [p, text, icon] (p)}
        <li>
          <a href={link(p)} aria-current={here(p)}><Icon name={icon} size={20} /><span>{text}</span></a>
          {#if p === '' && silos.length}
            <ul class="silos" aria-label="Your silos">
              {#each silos as e (e.silo.slug)}
                {@const ph = phaseOf(e.state.phase)}
                <li>
                  <a href={link('silo', e.silo.slug)} aria-current={page === 'silo' && slug === e.silo.slug ? 'page' : undefined}>
                    <span class="tone t-{ph.tone}" title={ph.word}><Icon name={ph.icon} size={16} /></span>
                    <span class="ell">{e.silo.name}</span><span class="offscreen">{ph.word}</span>
                  </a>
                </li>
              {/each}
            </ul>
          {/if}
        </li>
      {/each}
    </ul>
  </nav>

  <div class="stop"><Btn kind="danger" icon="stop" onclick={stopAll}>STOP EVERYTHING</Btn></div>
</header>

<style>
  header {
    position: sticky;
    top: 0;
    height: 100dvh;
    display: flex;
    flex-direction: column;
    gap: 1.25rem;
    padding: 1.5rem 1rem 1rem;
    border-right: 1px solid var(--line);
    overflow-y: auto;
  }
  .brand {
    display: flex;
    align-items: center;
    gap: 0.6rem;
    padding: 0 0.5rem;
    color: var(--ink);
    font-size: 1.25rem;
    font-weight: 750;
    letter-spacing: 0.02em;
    text-decoration: none;
  }
  .b1 {
    fill: var(--accent);
  }
  .b2 {
    stroke: var(--bg);
    stroke-width: 2.5;
  }
  nav {
    flex: 1;
  }
  nav > ul {
    display: flex;
    flex-direction: column;
    gap: 0.125rem;
  }
  nav a {
    display: flex;
    align-items: center;
    gap: 0.65rem;
    padding: 0.5rem 0.6rem;
    border-radius: var(--r2);
    color: var(--ink);
    text-decoration: none;
    font-weight: 550;
  }
  nav a:hover {
    background: var(--sunk);
  }
  nav > ul > li > a[aria-current] {
    color: var(--accent);
    font-weight: 700;
  }
  nav > ul > li:not(:has(.silos a[aria-current])) > a[aria-current],
  .silos a[aria-current] {
    background: var(--accent-soft);
  }
  .silos {
    margin: 0.125rem 0 0.5rem 1rem;
    border-left: 1px solid var(--line);
    padding-left: 0.4rem;
  }
  .silos a {
    gap: 0.5rem;
    font-size: 0.9375rem;
    font-weight: 450;
    padding: 0.3rem 0.5rem;
  }
  .ell {
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .stop :global(.btn) {
    width: 100%;
    font-weight: 700;
  }
  @media (max-width: 860px) {
    header {
      position: sticky;
      height: auto;
      flex-direction: row;
      justify-content: space-between;
      align-items: center;
      padding: 0.5rem 1rem;
      border-right: 0;
      border-bottom: 1px solid var(--line);
      background: var(--bg);
      z-index: 20;
      overflow: visible;
    }
    .brand {
      padding: 0;
    }
    .stop :global(.btn) {
      font-size: 0.875rem;
      padding-inline: 0.7rem;
    }
    nav {
      position: fixed;
      inset: auto 0 0 0;
      background: var(--surface);
      border-top: 1px solid var(--line);
      padding: 0.25rem 0.25rem calc(0.25rem + env(safe-area-inset-bottom));
      z-index: 20;
    }
    nav > ul {
      flex-direction: row;
      gap: 0;
    }
    nav > ul > li {
      flex: 1;
      min-width: 0;
    }
    nav > ul > li > a {
      flex-direction: column;
      gap: 0.15rem;
      padding: 0.4rem 0;
      font-size: 0.71875rem;
      min-height: 3.25rem;
    }
    .silos {
      display: none;
    }
    nav > ul > li > a[aria-current] {
      background: var(--accent-soft) !important;
    }
  }
</style>
