<script lang="ts">
  import { api, message } from '../lib/api';
  import { poll } from '../lib/poll';
  import { link } from '../lib/router.svelte';
  import { store } from '../lib/store.svelte';
  import { dateTime, parseTime } from '../lib/format';
  import type { TimEvent } from '../lib/types';
  import Btn from '../ui/Btn.svelte';
  import Empty from '../ui/Empty.svelte';
  import Loading from '../ui/Loading.svelte';
  import Notice from '../ui/Notice.svelte';
  import Pick from '../ui/Pick.svelte';
  import Pill from '../ui/Pill.svelte';

  let slug = $state('');
  let level = $state('all');
  let limit = $state(100);
  let list = $state.raw<TimEvent[] | null>(null);
  let error = $state('');

  async function load() {
    const want = slug;
    try {
      const l = await api.events(want, limit);
      if (want === slug) list = l;
      error = '';
    } catch (x) {
      error = message(x);
    }
  }
  $effect(() => {
    void slug;
    void limit;
    return poll(load);
  });

  const LEVEL: Record<string, [string, string, string]> = { info: ['idle', 'info', 'Info'], warn: ['warn', 'alert', 'Warning'], alarm: ['bad', 'shield', 'Alarm'] };
  const lv = (l: string) => LEVEL[l] ?? LEVEL.info;
  const days = $derived.by(() => {
    const out: { day: string; items: TimEvent[] }[] = [];
    for (const e of list ?? []) {
      if (level === 'important' ? e.level === 'info' : level === 'alarm' && e.level !== 'alarm') continue;
      const d = parseTime(e.at);
      const day = d ? d.toLocaleDateString(undefined, { weekday: 'long', day: 'numeric', month: 'long', year: 'numeric' }) : 'No date';
      if (out.at(-1)?.day !== day) out.push({ day, items: [] });
      out.at(-1)!.items.push(e);
    }
    return out;
  });
  const time = (s: string) => parseTime(s)?.toLocaleTimeString(undefined, { timeStyle: 'short' }) ?? '';
</script>

<div class="stack loose">
  <h1 tabindex="-1">Events</h1>
  <div class="two tools">
    <Pick label="Silo" bind:value={slug} options={[['', 'All silos'], ...(store.overview?.silos ?? []).map((e): [string, string] => [e.silo.slug, e.silo.name])]} />
    <Pick label="Show" bind:value={level} options={[['all', 'Everything'], ['important', 'Warnings and alarms'], ['alarm', 'Alarms only']]} />
  </div>
  {#if error}<Notice tone="bad">{error}</Notice>{/if}
  {#if !list}
    {#if !error}<Loading />{/if}
  {:else if !days.length}
    <div class="card"><Empty icon="list" title="Nothing here"><p>No events match.</p></Empty></div>
  {:else}
    {#each days as d (d.day)}
      <section class="card">
        <h2>{d.day}</h2>
        <ul>
          {#each d.items as e (e.id)}
            {@const l = lv(e.level)}
            <li>
              <time class="soft num small" datetime={e.at} title={dateTime(e.at)}>{time(e.at)}</time>
              <span class="lv"><Pill tone={l[0]} icon={l[1]} text={l[2]} /></span>
              <span class="text break">{#if e.slug}<a href={link('silo', e.slug)}>{store.name(e.slug)}</a>: {/if}{e.text}</span>
            </li>
          {/each}
        </ul>
      </section>
    {/each}
    {#if list.length >= limit && limit < 1000}<div><Btn onclick={() => { limit = Math.min(1000, limit + 300); }}>Show older</Btn></div>{/if}
  {/if}
</div>

<style>
  .tools {
    max-width: 36rem;
  }
  ul {
    margin-top: 0.5rem;
  }
  li {
    display: grid;
    grid-template-columns: 4.5rem 7rem 1fr;
    gap: 0.75rem;
    align-items: baseline;
    padding: 0.5rem 0;
    border-bottom: 1px solid var(--line);
  }
  li:last-child {
    border-bottom: 0;
  }
  @media (max-width: 640px) {
    li {
      grid-template-columns: auto 1fr;
      gap: 0.25rem 0.75rem;
    }
    .text {
      grid-column: 1 / -1;
    }
    time {
      order: 2;
      text-align: right;
    }
    .text {
      order: 3;
    }
  }
</style>
