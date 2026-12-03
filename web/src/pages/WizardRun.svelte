<script lang="ts">
  import { api } from '../lib/api';
  import { link } from '../lib/router.svelte';
  import { store } from '../lib/store.svelte';
  import { poll } from '../lib/poll';
  import { wizard } from '../lib/wizard.svelte';
  import AddTracker from '../silo/AddTracker.svelte';
  import PlugTest from '../silo/PlugTest.svelte';
  import Btn from '../ui/Btn.svelte';
  import CheckList from '../ui/CheckList.svelte';
  import Icon from '../ui/Icon.svelte';
  import Loading from '../ui/Loading.svelte';
  import Notice from '../ui/Notice.svelte';

  let { slug, startError }: { slug: string; startError: string } = $props();
  const e = $derived(store.entry(slug));
  const phase = $derived(e?.state.phase ?? 'starting');

  // Faster than usual while the person is watching.
  $effect(() => poll(store.refresh, 1500));
  $effect(() => () => wizard.reset());

  let adding = $state(false);
  let added = $state(false);

  type S = 'done' | 'now' | 'wait' | 'bad';
  const steps = $derived.by((): [string, S][] => {
    const tested = e?.state.plug_test;
    const running = phase === 'running';
    const bad = phase === 'blocked' || phase === 'failed';
    const vpnOk = phase === 'checking' || running || phase === 'blocked';
    return [
      ['Silo made', 'done'],
      ['VPN connected', vpnOk ? 'done' : bad ? 'bad' : phase === 'stopped' ? 'wait' : 'now'],
      ['Safety checks passed', running ? 'done' : phase === 'blocked' ? 'bad' : phase === 'checking' ? 'now' : 'wait'],
      ['Torrent client on', running ? 'done' : 'wait'],
      ['Plug test passed', tested ? (tested.ok ? 'done' : 'bad') : running ? 'now' : 'wait'],
    ];
  });
  const WORD: Record<S, [string, string, string]> = {
    done: ['ok', 'check', 'Done'],
    now: ['busy', 'spinner', 'Busy'],
    wait: ['idle', 'clock', 'Waiting'],
    bad: ['bad', 'x', 'Failed'],
  };
</script>

{#if !e}<Loading />{:else}
  <div class="stack loose wiz">
    <div>
      <p class="soft">New silo</p>
      <h1 tabindex="-1">{e.state.plug_test?.ok && phase === 'running' ? `${e.silo.name} is ready` : `Starting ${e.silo.name}`}</h1>
    </div>

    <ol class="card" aria-live="polite">
      {#each steps as [text, s], i (text)}
        {@const now = i === 4 && s === 'now' ? ['info', 'plug', 'Your turn'] : WORD[s]}
        <li class="t-{now[0]}"><span class="tone"><Icon name={now[1]} size={20} /></span><span class="grow" class:soft={s === 'wait'}>{text}</span><span class="tone small">{now[2]}</span></li>
      {/each}
    </ol>

    {#if startError}<Notice tone="bad" title="The silo was made, but did not start" live>{startError}</Notice>{/if}
    {#if phase === 'blocked' || phase === 'failed'}
      <Notice tone={phase === 'blocked' ? 'bad' : 'warn'} title={phase === 'blocked' ? 'A safety check failed. Torrents stay off.' : 'Something does not work yet'} live>
        {#if e.state.reason}<p>{e.state.reason}</p>{/if}
        <p>TIM keeps trying. If it does not get better, check the VPN settings.</p>
      </Notice>
      <div class="row">
        <a class="btn" href={link('silo', slug, 'settings')}>Change settings</a>
        <a class="btn" href={link('silo', slug, 'logs')}>See the VPN log</a>
      </div>
    {:else if phase === 'stopped'}
      <div><Btn kind="primary" icon="play" onclick={async () => store.putState(await api.act(slug, 'start'))}>Start silo</Btn></div>
    {/if}

    {#if e.state.checks.length}
      <section class="card stack"><h2>Safety checks</h2><CheckList checks={e.state.checks} /></section>
    {/if}

    {#if phase === 'running' || e.state.plug_test}
      <section class="card stack">
        <h2>Last step: plug test</h2>
        <p>This turns off each way out on purpose, then tries to escape. It proves that nothing leaks.</p>
        <PlugTest {e} primary={!e.state.plug_test} />
      </section>
    {/if}

    {#if phase === 'running'}
      <section class="card stack">
        <h2>What now?</h2>
        <ol class="next">
          <li>Already have this account? Tell the tracker’s staff that your address changes.</li>
          <li><a href={link('silo', slug, 'browser')}>Open the silo’s browser</a> and log in to the tracker.</li>
          <li>Add the tracker to Prowlarr, below. Then <a href={link('connections')}>link Sonarr, Radarr and Lidarr</a>.</li>
        </ol>
        <div><a class="btn" href={link('silo', slug)}>Go to the silo</a></div>
      </section>
    {/if}

    <!-- A short check must not throw away what is being typed. -->
    {#if phase === 'running' || adding}
      <section class="card stack" class:loose={adding}>
        {#if adding}
          <AddTracker {e} onadded={() => { added = true; return store.refresh(); }} onclose={() => (adding = false)} />
        {:else}
          <h2>Add this tracker to Prowlarr</h2>
          <p>Then Sonarr, Radarr and Lidarr can search it, always through this silo. You need your login for the tracker, or its API key.</p>
          {#if added || e.silo.indexers.length}<Notice tone="ok"><span>This silo has a tracker in Prowlarr. <a href={link('silo', slug, 'tracker')}>See it</a></span></Notice>{/if}
          <div><Btn icon="plus" onclick={() => (adding = true)}>{added || e.silo.indexers.length ? 'Add another tracker' : 'Add this tracker to Prowlarr'}</Btn></div>
        {/if}
      </section>
    {/if}
  </div>
{/if}

<style>
  .wiz {
    max-width: 54rem;
  }
  ol.card li {
    display: flex;
    gap: 0.75rem;
    align-items: center;
    padding: 0.5rem 0;
    font-weight: 600;
  }
  .next {
    list-style: decimal;
    padding-left: 1.25rem;
    display: flex;
    flex-direction: column;
    gap: 0.35rem;
  }
</style>
