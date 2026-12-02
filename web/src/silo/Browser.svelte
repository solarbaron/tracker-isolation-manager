<script lang="ts">
  import { untrack } from 'svelte';
  import { api, ApiError, message } from '../lib/api';
  import { store } from '../lib/store.svelte';
  import { webExitWords } from '../lib/words';
  import type { Entry } from '../lib/types';
  import Btn from '../ui/Btn.svelte';
  import Empty from '../ui/Empty.svelte';
  import Icon from '../ui/Icon.svelte';
  import Loading from '../ui/Loading.svelte';
  import Notice from '../ui/Notice.svelte';

  let { e }: { e: Entry } = $props();
  const slug = $derived(e.silo.slug);
  const on = $derived(e.state.parts.browser?.state === 'running');
  const usable = $derived(e.state.phase === 'running' || e.state.phase === 'blocked' || e.state.phase === 'checking');

  // A ticket is a short-lived address for the browser's screen. The frame has no
  // access to this page or its login, even if the browser were taken over.
  let path = $state('');
  let error = $state('');
  let round = $state(0);

  async function open(stale: () => boolean) {
    path = '';
    error = '';
    let ticket = '';
    for (let tries = 0; tries < 40 && !stale(); tries++) {
      try {
        ticket ||= await api.browserTicket(slug);
        // The browser is "on" a few seconds before its screen can be shown.
        const r = await fetch(ticket, { credentials: 'same-origin', cache: 'no-store' });
        if (stale()) return;
        if (r.ok) {
          path = ticket;
          return;
        }
        if (r.status < 500) ticket = '';
      } catch (x) {
        ticket = '';
        if (x instanceof ApiError && x.status >= 400 && x.status < 500) {
          if (!stale()) error = message(x);
          return;
        }
      }
      await new Promise((done) => setTimeout(done, 1500));
    }
    if (!stale()) error = 'The browser did not answer. Close it and open it again.';
  }

  $effect(() => {
    void round;
    if (!on) {
      path = '';
      return;
    }
    let over = false;
    untrack(() => open(() => over));
    return () => {
      over = true;
    };
  });

  async function start() {
    store.putState(await api.act(slug, 'browser-start'));
    round++;
  }
  async function stop() {
    store.putState(await api.act(slug, 'browser-stop'));
    await store.refresh();
  }
</script>

<div class="stack">
  {#if on}
    <div class="row">
      {#if path}<a class="btn" href={path} target="_blank" rel="noopener noreferrer"><Icon name="full" size={16} />Full screen<span class="offscreen"> (opens a new tab)</span></a>{/if}
      <Btn icon="refresh" onclick={() => { round++; }}>Reload view</Btn>
      <Btn icon="square" onclick={stop}>Close browser</Btn>
      <span class="soft">The website sees: <span class="mono">{e.state.web_ip || 'not known'}</span> ({webExitWords(e.silo)})</span>
    </div>
    {#if error}<Notice tone="warn" live>{error}</Notice>{/if}
    <div class="screen">
      {#if path}
        <iframe title="Browser of {e.silo.name}" src={path} sandbox="allow-scripts" allow="clipboard-read; clipboard-write" referrerpolicy="no-referrer" onerror={() => round++}></iframe>
      {:else if !error}
        <div class="wait"><Loading text="The browser is opening…" /></div>
      {/if}
    </div>
    <p class="soft">Downloads stay inside the silo. They don’t go to this computer. Cookies and logins stay there too. Screen frozen? Press “Reload view”.</p>
  {:else}
    <div class="card">
      <Empty icon="globe" title="The browser is closed">
        <p>This is a Firefox that runs inside the silo. {e.silo.domains[0] ?? 'The website'} sees {e.silo.web.kind === 'home' ? 'your home address, as you chose' : 'the silo’s address, never yours'}.</p>
        {#if !usable}<Notice tone="warn">Start the silo first.</Notice>{/if}
        <Btn kind="primary" icon="globe" disabled={!usable} onclick={start}>Open browser</Btn>
        <p class="small">Uses about 1 GB of memory while open. Downloads stay inside the silo.</p>
      </Empty>
    </div>
  {/if}
</div>

<style>
  .screen {
    aspect-ratio: 16 / 9;
    min-height: 22rem;
    max-height: 80dvh;
    width: 100%;
    border: 1px solid var(--line2);
    border-radius: var(--r);
    overflow: hidden;
    background: #10181a;
  }
  iframe {
    width: 100%;
    height: 100%;
    border: 0;
    display: block;
  }
  .wait {
    height: 100%;
    display: grid;
    place-items: center;
    background: var(--sunk);
  }
  @media (max-width: 860px) {
    .screen {
      aspect-ratio: auto;
      height: 62dvh;
    }
  }
</style>
