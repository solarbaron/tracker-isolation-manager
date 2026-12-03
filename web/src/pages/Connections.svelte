<script lang="ts">
  import { api, message } from '../lib/api';
  import { poll } from '../lib/poll';
  import { link } from '../lib/router.svelte';
  import { said, store } from '../lib/store.svelte';
  import { hostOf, inDomains } from '../lib/trackers';
  import type { AppKind, ArrProwlarr, Finding, ProwlarrStatus, Tracker } from '../lib/types';
  import TrackerRow from '../silo/TrackerRow.svelte';
  import Btn from '../ui/Btn.svelte';
  import Findings from '../ui/Findings.svelte';
  import Icon from '../ui/Icon.svelte';
  import Loading from '../ui/Loading.svelte';
  import Notice from '../ui/Notice.svelte';
  import Pick from '../ui/Pick.svelte';
  import Text from '../ui/Text.svelte';
  import ManualProwlarr from './ManualProwlarr.svelte';
  import ProwlarrCard from './ProwlarrCard.svelte';

  interface Row {
    id: string | number;
    kind: AppKind;
    name: string;
    url: string;
    key: string;
    has_key: boolean;
  }
  const KINDS: [string, string][] = [['sonarr', 'Sonarr (series)'], ['radarr', 'Radarr (films)'], ['lidarr', 'Lidarr (music)']];
  const PORT: Record<string, number> = { sonarr: 8989, radarr: 7878, lidarr: 8686 };
  const TITLE: Record<string, string> = { sonarr: 'Sonarr', radarr: 'Radarr', lidarr: 'Lidarr' };

  let loaded = $state(false);
  let error = $state('');
  let prow = $state<ArrProwlarr & { key: string; saved: string }>({ url: '', key: '', has_key: false, auto: false, can_auto: false, saved: '' });
  let apps = $state<Row[]>([]);

  let status = $state.raw<ProwlarrStatus | null>(null);

  let trackers = $state.raw<Tracker[] | null>(null);
  let trackerError = $state('');
  // tracker id -> the silo picked here
  let owner = $state<Record<number, string>>({});

  let findings = $state.raw<Finding[] | null>(null);
  let changes = $state.raw<string[] | null>(null);

  async function load() {
    try {
      const a = await api.arr();
      prow = { ...a.prowlarr, key: '', saved: a.prowlarr.url };
      apps = a.apps.map((x) => ({ id: x.id, kind: x.kind, name: x.name, url: x.url, key: '', has_key: x.has_key }));
      loaded = true;
      error = '';
    } catch (x) {
      error = message(x);
      return;
    }
    if (canAsk) await loadTrackers();
  }
  const canAsk = $derived(prow.auto || (!!prow.url && prow.has_key));

  async function loadTrackers() {
    trackerError = '';
    try {
      if (!store.overview) await store.refresh();
      trackers = await api.trackers();
      owner = Object.fromEntries(trackers.map((t) => [t.id, savedOwner(t.id)]));
    } catch (x) {
      trackerError = message(x);
    }
  }
  const savedOwner = (id: number) => store.overview?.silos.find((e) => e.silo.indexers.includes(id))?.silo.slug ?? '';

  async function loadStatus() {
    try {
      status = await api.prowlarr();
    } catch (x) {
      status = { auto: true, ready: false, problem: message(x), page_user: '', page_pass: '', own_login: false };
    }
    // It just became ready: ask again.
    if (status.ready && prow.auto && trackerError) await loadTrackers();
  }
  $effect(() => {
    if (prow.auto) return poll(loadStatus, 10_000);
  });

  load();

  const badUrl = (u: string) => (u && !/^https?:\/\/[^\s/]+/.test(u) ? 'It should look like http://prowlarr:9696.' : '');
  const wrong = $derived((!prow.auto && !!badUrl(prow.url)) || apps.some((a) => !a.url || badUrl(a.url)));

  function add() {
    const kind = (['sonarr', 'radarr', 'lidarr'] as AppKind[]).find((k) => !apps.some((a) => a.kind === k)) ?? 'sonarr';
    apps.push({ id: '', kind, name: TITLE[kind], url: '', key: '', has_key: false });
  }

  async function save() {
    await api.saveArr({
      // Left out = stays as it is.
      ...(prow.auto ? {} : { prowlarr: { url: prow.url.trim(), key: prow.key.trim() } }),
      // A new app has no id yet: the server picks one.
      apps: apps.map(({ id, kind, name, url, key }) => ({ ...(id === '' ? {} : { id }), kind, name: name.trim() || TITLE[kind], url: url.trim(), key: key.trim() })),
    });
    said('Saved');
    await load();
  }

  const moved = $derived((trackers ?? []).some((t) => (owner[t.id] ?? '') !== savedOwner(t.id)));
  async function saveOwners() {
    // TIM adds and removes trackers by itself, so start from the newest lists.
    await store.refresh();
    const known = new Set((trackers ?? []).map((t) => t.id));
    const todo = (store.overview?.silos ?? [])
      .map(({ silo }) => {
        const mine = (trackers ?? []).filter((t) => owner[t.id] === silo.slug).map((t) => t.id);
        // Keep ids Prowlarr does not show right now.
        const next = [...silo.indexers.filter((id) => !known.has(id)), ...mine].sort((a, b) => a - b);
        return { silo, next };
      })
      .filter(({ silo, next }) => JSON.stringify(next) !== JSON.stringify([...silo.indexers].sort((a, b) => a - b)));
    // Take away first, so no tracker is ever in two silos at once.
    todo.sort((a, b) => a.next.length - a.silo.indexers.length - (b.next.length - b.silo.indexers.length));
    for (const { silo, next } of todo) {
      const gone = silo.indexers.filter((id) => next.includes(id));
      if (gone.length !== silo.indexers.length) store.put(await api.updateSilo(silo.slug, { indexers: gone }));
    }
    for (const { silo, next } of todo) {
      const now = store.entry(silo.slug)?.silo ?? silo;
      if (JSON.stringify(now.indexers) !== JSON.stringify(next)) store.put(await api.updateSilo(silo.slug, { indexers: next }));
    }
    said('Saved. Press “Apply settings” to use it.');
    await loadTrackers();
  }

  /** Is the tracker's host one of the silo's names? */
  function fits(t: Tracker, slug: string): boolean {
    const host = hostOf(t.url);
    return !host || inDomains(host, store.entry(slug)?.silo.domains ?? []);
  }
  function put(id: number, t: Tracker | null) {
    trackers = (trackers ?? []).flatMap((x) => (x.id !== id ? [x] : t ? [t] : []));
  }
  /** Silos with nothing to search yet. */
  const without = $derived((store.overview?.silos ?? []).filter((e) => !(trackers ?? []).some((t) => owner[t.id] === e.silo.slug)));

  async function audit() {
    changes = null;
    findings = await api.audit();
  }
  async function sync() {
    const r = await api.sync();
    changes = r.changes;
    findings = r.findings;
    await loadTrackers();
  }
</script>

<div class="stack loose">
  <div class="stack tight">
    <h1 tabindex="-1">Connections</h1>
    <p>Links your apps to the silos. <b>Prowlarr</b> searches the trackers. <b>Sonarr, Radarr and Lidarr</b> ask it for series, films and music.</p>
  </div>
  {#if error}<Notice tone="bad">{error}</Notice>{/if}
  {#if !loaded}
    {#if !error}<Loading />{/if}
  {:else}
    {#if prow.auto}<ProwlarrCard p={status} {badUrl} onchange={() => Promise.all([loadStatus(), loadTrackers()])} onother={load} />{/if}
    <section class="card stack loose">
      <div>
        <h2>Apps</h2>
        <p class="soft">You find an app’s API key (its own password) under Settings, General.</p>
      </div>
      {#if !prow.auto}<ManualProwlarr bind:prow {badUrl} />{/if}
      {#each apps as a, i (a)}
        <fieldset class="app">
          <legend>{a.name || TITLE[a.kind]}</legend>
          <div class="two">
            <Pick label="Kind" bind:value={a.kind} options={KINDS} />
            <Text label="Name" bind:value={a.name} maxlength={40} />
            <Text label="Address" mono bind:value={a.url} placeholder="http://{a.kind}:{PORT[a.kind]}" error={badUrl(a.url)} />
            <Text label="API key" secret mono bind:value={a.key} saved={a.has_key} />
          </div>
          <div><Btn small kind="quiet" icon="trash" onclick={() => apps.splice(i, 1)}>Remove {a.name || TITLE[a.kind]}</Btn></div>
        </fieldset>
      {/each}
      <div class="row">
        <Btn kind="primary" disabled={wrong} onclick={save}>Save</Btn>
        <Btn icon="plus" onclick={add}>Add an app</Btn>
      </div>
    </section>

    <section class="card stack">
      <div>
        <h2>Trackers</h2>
        <p class="soft">These are the trackers (“indexers”) inside Prowlarr. Each is searched only through its own silo.</p>
      </div>
      {#if trackerError}
        <Notice tone="warn">{trackerError}</Notice>
        <div><Btn small icon="refresh" onclick={loadTrackers}>Try again</Btn></div>
      {:else if !canAsk}<p class="soft">Fill in Prowlarr above first.</p>
      {:else if !trackers}<Loading text="Asking Prowlarr…" />
      {:else}
        {#if trackers.length}
          <ul>
            {#each trackers as t (t.id)}
              {@const saved = savedOwner(t.id) || t.slug}
              <TrackerRow {t} e={saved ? store.entry(saved) : undefined} onchange={(n) => put(t.id, n)}>
                <div class="sel">
                  <Pick label="Silo for {t.name}" hideLabel bind:value={() => owner[t.id] ?? '', (v) => (owner[t.id] = v)} options={[['', 'No silo: never searched'], ...(store.overview?.silos ?? []).map((e): [string, string] => [e.silo.slug, e.silo.name])]} />
                  {#if owner[t.id] && !fits(t, owner[t.id])}<span class="warn t-warn"><Icon name="alert" size={15} />Not a website of this silo</span>{/if}
                </div>
              </TrackerRow>
            {/each}
          </ul>
          <div><Btn kind="primary" disabled={!moved} onclick={saveOwners}>Save choices</Btn></div>
        {:else}<p class="soft">Prowlarr has no trackers yet.</p>{/if}
        {#if without.length}
          <p>Add a tracker for: {#each without as e, i (e.silo.slug)}{i ? ', ' : ''}<a href={link('silo', e.silo.slug, 'tracker')}>{e.silo.name}</a>{/each}</p>
        {/if}
      {/if}
    </section>

    <section class="card stack">
      <div>
        <h2>Check and apply</h2>
        <p class="soft">“Check” only looks. “Apply settings” changes the apps, so every tracker uses its own silo.</p>
      </div>
      <div class="row">
        <Btn icon="search" onclick={audit}>Check</Btn>
        <Btn kind="primary" icon="refresh" onclick={sync}>Apply settings</Btn>
      </div>
      <div class="stack" aria-live="polite">
        {#if changes}
          {#if changes.length}
            <Notice tone="ok" title="Changed"><ul class="dots">{#each changes as c, i (i)}<li>{c}</li>{/each}</ul></Notice>
          {:else}<Notice tone="ok">Everything was already right. Nothing changed.</Notice>{/if}
        {/if}
        {#if findings}
          {#if !findings.length}{#if !changes}<Notice tone="ok" title="All good">No problems found.</Notice>{/if}
          {:else}
            <Findings {findings} />
          {/if}
        {/if}
      </div>
    </section>
  {/if}
</div>

<style>
  .app {
    display: flex;
    flex-direction: column;
    gap: 0.5rem;
    padding-bottom: 1.25rem;
    border-bottom: 1px solid var(--line);
  }
  @media (min-width: 641px) {
    .app .two {
      grid-template-columns: 1fr 1fr;
    }
  }
  legend {
    font-size: 1.0625rem;
  }
  .sel {
    flex: 0 1 17rem;
    min-width: 12rem;
  }
  .warn {
    display: flex;
    gap: 0.35rem;
    align-items: center;
    margin-top: 0.25rem;
    font-size: 0.875rem;
    font-weight: 600;
    color: var(--fg);
  }
  .dots {
    list-style: disc;
    padding-left: 1.1rem;
  }
  @media (max-width: 640px) {
    .sel {
      flex: 1 1 100%;
    }
  }
</style>
