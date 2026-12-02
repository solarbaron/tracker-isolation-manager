<script lang="ts">
  import { untrack } from 'svelte';
  import { api } from '../lib/api';
  import { ago, parseTime } from '../lib/format';
  import { link } from '../lib/router.svelte';
  import { said, store } from '../lib/store.svelte';
  import type { Cross, CrossSilo, Entry } from '../lib/types';
  import Btn from '../ui/Btn.svelte';
  import Choice from '../ui/Choice.svelte';
  import Notice from '../ui/Notice.svelte';
  import Phase from '../ui/Phase.svelte';
  import Text from '../ui/Text.svelte';
  import Toggle from '../ui/Toggle.svelte';

  let { s, entry, onchange }: { s: CrossSilo; entry?: Entry; onchange: () => Promise<void> } = $props();

  const copyOf = (c: Cross): Cross => ({ ...c, library: Object.fromEntries(Object.entries(c.library).map(([k, v]) => [k, [...v]])) });
  let d = $state(untrack(() => copyOf(s.cross)));
  let folders = $state<Record<string, string>>({});
  // Nothing typed yet: follow the server.
  let dirty = $state(false);
  $effect(() => {
    const c = s.cross;
    untrack(() => {
      if (dirty) return;
      d = copyOf(c);
      folders = Object.fromEntries(Object.entries(c.library).map(([k, v]) => [k, v.join('\n')]));
    });
  });

  const rule = $derived(entry?.silo.rules.cross_seed_allowed ?? 'unknown');
  const roots = $derived(Object.keys(store.overview?.storage ?? {}).sort());
  const FOLDER = /^[A-Za-z0-9_][A-Za-z0-9_.-]*(\/[A-Za-z0-9_][A-Za-z0-9_.-]*)*$/;
  const lines = (n: string) => (folders[n] ?? '').split('\n').map((x) => x.trim().replace(/^\/+|\/+$/g, '')).filter(Boolean);
  const badFolder = $derived(roots.flatMap(lines).find((f) => !FOLDER.test(f) || f.split('/').includes('silos')) ?? '');
  const badDelay = $derived(!(d.delay_secs >= 30 && d.delay_secs <= 3600));
  const badLimit = $derived(!(d.limit >= 1 && d.limit <= 1000));

  async function save() {
    const library: Record<string, string[]> = {};
    for (const n of roots) if (lines(n).length) library[n] = lines(n);
    await api.saveCross(s.slug, { ...$state.snapshot(d), library });
    dirty = false;
    said('Cross-seed settings saved');
    await onchange();
  }
  async function quick() {
    // A switch works at once; the other boxes wait for Save.
    const { share, receive } = d;
    try {
      await api.saveCross(s.slug, { ...s.cross, share, receive });
    } finally {
      await onchange();
    }
    said('Saved');
  }
  async function run() {
    await api.runCross(s.slug);
    said('Search started');
    await onchange();
  }
</script>

<section class="card stack">
  <div class="row between">
    <h2><a href={link('silo', s.slug)}>{entry?.silo.name ?? s.slug}</a></h2>
    {#if entry}<Phase phase={entry.state.phase} />{/if}
  </div>

  {#if rule === 'no'}<Notice tone="bad">This tracker forbids cross-seeding, so it can’t receive files.</Notice>
  {:else if rule === 'unknown'}<Notice tone="warn"><span>Check if this tracker allows cross-seeding. <a href={link('silo', s.slug, 'rules')}>Fill in the rule</a></span></Notice>{/if}

  <Toggle label="Share its files" hint="Other silos may use its finished files." bind:checked={d.share} onchange={() => quick().catch(() => {})} />
  <Toggle label="Receive matches" hint="Matching torrents are added here and checked byte by byte." bind:checked={d.receive} disabled={rule === 'no' && !d.receive} onchange={() => quick().catch(() => {})} />

  <div class="row between">
    <span class="soft">{s.running ? 'Searching now…' : parseTime(s.last_run) ? `Last search: ${ago(s.last_run)}` : 'Never searched'}</span>
    <Btn small icon="search" busy={s.running} disabled={!s.cross.receive} onclick={run}>Search now</Btn>
  </div>

  <details oninput={() => (dirty = true)} onchange={() => (dirty = true)}>
    <summary>Details</summary>
    <div class="stack gap">
      <Choice legend="How files are linked" bind:value={d.link_type} options={[
        { value: 'hardlink', label: 'Hardlink', hint: 'Works on all disks. Both silos use the very same file.' },
        { value: 'reflink', label: 'Reflink', hint: 'Safer: a change here can’t damage the original. Needs ZFS cloning.' },
      ]} />
      <Choice legend="How exact must a match be?" bind:value={d.match} options={[
        { value: 'strict', label: 'Exact', hint: 'Same names and sizes. Safe choice.' },
        { value: 'flexible', label: 'Flexible', hint: 'Other names are fine. May download small missing bits.' },
      ]} />
      {#if d.match === 'flexible' && d.link_type === 'hardlink'}<Notice tone="warn">With hardlinks, a missing bit that is downloaded here can change the other silo’s file. Choose “Exact”, or use reflinks.</Notice>{/if}
      <div class="two">
        <Text label="Wait between searches (seconds)" type="number" inputmode="numeric" min={30} bind:value={d.delay_secs} error={badDelay ? 'From 30 to 3600.' : ''} />
        <Text label="Searches per run" type="number" inputmode="numeric" min={1} max={1000} bind:value={d.limit} error={badLimit ? 'From 1 to 1000.' : ''} />
      </div>
      {#each roots as n (n)}
        <Text label="Extra folders on “{n}”" area mono bind:value={folders[n]} hint="One per line, for example films. Files in there may be used too." />
      {/each}
      {#if badFolder}<p class="err" role="alert">“{badFolder}” can’t be used. Use letters, numbers, dots and dashes, and never the silos folder.</p>{/if}
      <div><Btn kind="primary" disabled={!!badFolder || badDelay || badLimit} onclick={save}>Save</Btn></div>
    </div>
  </details>
</section>

<style>
  h2 a {
    color: var(--ink);
    text-decoration: none;
  }
  h2 a:hover {
    text-decoration: underline;
  }
  summary {
    cursor: pointer;
    font-weight: 600;
    color: var(--accent);
    padding: 0.35rem 0;
  }
  .gap {
    padding-top: 0.75rem;
  }
</style>
