<script lang="ts">
  import type { Snippet } from 'svelte';
  import { api, message } from '../lib/api';
  import { ask, said, store } from '../lib/store.svelte';
  import { hostOf } from '../lib/trackers';
  import type { Entry, Tracker } from '../lib/types';
  import Btn from '../ui/Btn.svelte';
  import Icon from '../ui/Icon.svelte';
  import Pill from '../ui/Pill.svelte';

  interface Props {
    t: Tracker;
    /** Its silo. Without one, nothing can be done here. */
    e?: Entry;
    /** null = it was removed. */
    onchange: (t: Tracker | null) => void;
    children?: Snippet;
  }
  let { t, e, onchange, children }: Props = $props();

  const running = $derived(e?.state.phase === 'running');
  let result = $state<{ ok: boolean; text: string } | null>(null);

  async function act(action: 'enable' | 'disable' | 'test') {
    if (!e) return;
    result = null;
    const waited = t.waiting;
    try {
      const n = await api.trackerAct(e.silo.slug, t.id, action);
      if (n) onchange(n);
      if (action === 'test') result = { ok: true, text: 'The test worked.' };
      else said(action === 'enable' ? `${t.name} is on` : waited ? `${t.name} stays off` : `${t.name} is off`);
    } catch (x) {
      result = { ok: false, text: message(x) };
    }
  }

  async function remove() {
    if (!e) return;
    const yes = await ask({
      title: `Remove ${t.name} from Prowlarr?`,
      text: ['It is no longer searched, and Prowlarr forgets its login.', 'Your account, your torrents and the silo stay as they are.'],
      yes: 'Remove tracker',
      danger: true,
    });
    if (!yes) return;
    result = null;
    try {
      await api.removeTracker(e.silo.slug, t.id);
      said(`${t.name} was removed`);
      onchange(null);
      await store.refresh();
    } catch (x) {
      result = { ok: false, text: message(x) };
    }
  }
</script>

<li>
  <div class="top">
    <div class="grow what"><b>{t.name}</b><br /><span class="soft small mono break">{hostOf(t.url) || t.url}</span></div>
    <Pill tone={t.enabled ? 'ok' : 'idle'} icon={t.enabled ? 'check' : 'pause'} text={t.enabled ? 'On' : t.waiting ? 'Waiting' : 'Off'} />
    {@render children?.()}
  </div>
  {#if t.problem}<p class="line t-bad"><span class="tone"><Icon name="alert" size={16} /></span><span>{t.problem}</span></p>{/if}
  {#if t.waiting}<p class="soft small">It is off now. TIM turns it on when the silo runs.</p>{/if}
  {#if e}
    <div class="row">
      {#if t.enabled}<Btn small icon="pause" label="Turn off {t.name}" onclick={() => act('disable')}>Turn off</Btn>
      {:else}<Btn small icon="play" label="Turn on {t.name}" disabled={!running} onclick={() => act('enable')}>Turn on</Btn>{/if}
      {#if t.waiting}<Btn small icon="pause" label="Keep {t.name} off" onclick={() => act('disable')}>Keep it off</Btn>{/if}
      <Btn small icon="search" label="Test {t.name}" disabled={!running} onclick={() => act('test')}>Test</Btn>
      <Btn small kind="quiet" icon="trash" label="Remove {t.name}" onclick={remove}>Remove</Btn>
      {#if !running}<span class="soft small">Start the silo to {t.enabled || t.waiting ? '' : 'turn it on or '}test it.</span>{/if}
    </div>
  {/if}
  <div class="live" aria-live="polite">
    {#if result}<p class="line t-{result.ok ? 'ok' : 'bad'}"><span class="tone"><Icon name={result.ok ? 'check' : 'alert'} size={16} /></span><span class="break">{result.text}</span></p>{/if}
  </div>
</li>

<style>
  li {
    display: flex;
    flex-direction: column;
    gap: 0.5rem;
    padding: 0.75rem 0;
    border-bottom: 1px solid var(--line);
  }
  li:last-child {
    border-bottom: 0;
    padding-bottom: 0;
  }
  .top {
    display: flex;
    flex-wrap: wrap;
    gap: 0.5rem 1rem;
    align-items: center;
  }
  .what {
    flex-basis: 10rem;
  }
  /* Nothing to say: take no room, but stay there for screen readers. */
  .live:empty {
    margin-top: -0.5rem;
  }
  .line {
    display: flex;
    gap: 0.4rem;
    align-items: flex-start;
    font-size: 0.9375rem;
  }
  .line .tone {
    padding-top: 0.2rem;
  }
</style>
