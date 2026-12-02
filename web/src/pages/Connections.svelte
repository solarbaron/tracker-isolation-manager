<script lang="ts">
  import { api, message, toInput } from '../lib/api';
  import { said, store } from '../lib/store.svelte';
  import type { AppKind, Finding, Indexer } from '../lib/types';
  import Btn from '../ui/Btn.svelte';
  import Icon from '../ui/Icon.svelte';
  import Loading from '../ui/Loading.svelte';
  import Notice from '../ui/Notice.svelte';
  import Pick from '../ui/Pick.svelte';
  import Pill from '../ui/Pill.svelte';
  import Text from '../ui/Text.svelte';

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
  let prow = $state({ url: '', key: '', has_key: false });
  let apps = $state<Row[]>([]);

  let indexers = $state.raw<Indexer[] | null>(null);
  let indexError = $state('');
  // indexer id -> silo slug
  let owner = $state<Record<number, string>>({});

  let findings = $state.raw<Finding[] | null>(null);
  let changes = $state.raw<string[] | null>(null);

  async function load() {
    try {
      const a = await api.arr();
      prow = { url: a.prowlarr.url, key: '', has_key: a.prowlarr.has_key };
      apps = a.apps.map((x) => ({ id: x.id, kind: x.kind, name: x.name, url: x.url, key: '', has_key: x.has_key }));
      loaded = true;
      error = '';
    } catch (x) {
      error = message(x);
      return;
    }
    if (prow.url && prow.has_key) await loadIndexers();
  }
  async function loadIndexers() {
    indexError = '';
    try {
      if (!store.overview) await store.refresh();
      indexers = await api.indexers();
      const o: Record<number, string> = {};
      for (const i of indexers) o[i.id] = store.overview?.silos.find((e) => e.silo.indexers.includes(i.id))?.silo.slug ?? '';
      owner = o;
    } catch (x) {
      indexError = message(x);
    }
  }
  load();

  const badUrl = (u: string) => (u && !/^https?:\/\/[^\s/]+/.test(u) ? 'It should look like http://prowlarr:9696.' : '');
  const wrong = $derived(!!badUrl(prow.url) || apps.some((a) => !a.url || badUrl(a.url)));

  function add() {
    const kind = (['sonarr', 'radarr', 'lidarr'] as AppKind[]).find((k) => !apps.some((a) => a.kind === k)) ?? 'sonarr';
    apps.push({ id: '', kind, name: TITLE[kind], url: '', key: '', has_key: false });
  }

  async function save() {
    await api.saveArr({
      prowlarr: { url: prow.url.trim(), key: prow.key.trim() },
      // A new app has no id yet: the server picks one.
      apps: apps.map(({ id, kind, name, url, key }) => ({ ...(id === '' ? {} : { id }), kind, name: name.trim() || TITLE[kind], url: url.trim(), key: key.trim() })),
    });
    said('Saved');
    await load();
  }

  const moved = $derived(
    (indexers ?? []).some((i) => (owner[i.id] ?? '') !== (store.overview?.silos.find((e) => e.silo.indexers.includes(i.id))?.silo.slug ?? '')),
  );
  async function saveOwners() {
    const known = new Set((indexers ?? []).map((i) => i.id));
    const todo = (store.overview?.silos ?? [])
      .map(({ silo }) => {
        const mine = (indexers ?? []).filter((i) => owner[i.id] === silo.slug).map((i) => i.id);
        // Keep ids Prowlarr does not show right now.
        const next = [...silo.indexers.filter((id) => !known.has(id)), ...mine].sort((a, b) => a - b);
        return { silo, next };
      })
      .filter(({ silo, next }) => JSON.stringify(next) !== JSON.stringify([...silo.indexers].sort((a, b) => a - b)));
    // Take away first, so no indexer is ever in two silos at once.
    todo.sort((a, b) => a.next.length - a.silo.indexers.length - (b.next.length - b.silo.indexers.length));
    for (const { silo, next } of todo) {
      const gone = silo.indexers.filter((id) => next.includes(id));
      if (gone.length !== silo.indexers.length) store.put(await api.updateSilo(silo.slug, { ...toInput(silo), indexers: gone }));
    }
    for (const { silo, next } of todo) {
      const now = store.entry(silo.slug)?.silo ?? silo;
      if (JSON.stringify(now.indexers) !== JSON.stringify(next)) store.put(await api.updateSilo(silo.slug, { ...toInput(now), indexers: next }));
    }
    said('Saved. Press “Apply settings” to use it.');
  }

  /** Is the tracker's host one of the silo's names? */
  function fits(i: Indexer, slug: string): boolean {
    const domains = store.entry(slug)?.silo.domains ?? [];
    return !i.host || domains.some((x) => i.host === x || i.host.endsWith('.' + x));
  }

  async function audit() {
    changes = null;
    findings = await api.audit();
  }
  async function sync() {
    const r = await api.sync();
    changes = r.changes;
    findings = r.findings;
    await loadIndexers();
  }

  const LEVEL: Record<string, [string, string, string]> = {
    alarm: ['bad', 'alert', 'Danger'], error: ['bad', 'alert', 'Danger'], bad: ['bad', 'alert', 'Danger'],
    warn: ['warn', 'alert', 'Warning'], warning: ['warn', 'alert', 'Warning'],
    ok: ['ok', 'check', 'Good'], info: ['info', 'info', 'Note'],
  };
  const level = (l: string) => LEVEL[l] ?? LEVEL.info;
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
    <section class="card stack loose">
      <div>
        <h2>Apps</h2>
        <p class="soft">You find an app’s API key (its own password) under Settings, General.</p>
      </div>
      <fieldset class="app">
        <legend>Prowlarr</legend>
        <div class="two">
          <Text label="Address" mono bind:value={prow.url} placeholder="http://prowlarr:9696" error={badUrl(prow.url)} />
          <Text label="API key" secret mono bind:value={prow.key} saved={prow.has_key} />
        </div>
      </fieldset>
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
        <h2>Which search belongs to which silo?</h2>
        <p class="soft">These are the trackers (“indexers”) inside Prowlarr. Each is searched only through its own silo.</p>
      </div>
      {#if indexError}<Notice tone="warn">{indexError}</Notice>
      {:else if !prow.url || !prow.has_key}<p class="soft">Fill in Prowlarr above first.</p>
      {:else if !indexers}<Loading text="Asking Prowlarr…" />
      {:else if !indexers.length}<p class="soft">Prowlarr has no trackers yet. Add them in Prowlarr.</p>
      {:else}
        <ul class="own">
          {#each indexers as i (i.id)}
            <li>
              <div class="grow"><b>{i.name}</b> {#if !i.enabled}<span class="soft">(off in Prowlarr)</span>{/if}<br /><span class="soft small mono break">{i.host}</span></div>
              <div class="sel">
                <Pick label="Silo for {i.name}" hideLabel bind:value={() => owner[i.id] ?? '', (v) => (owner[i.id] = v)} options={[['', 'No silo: never searched'], ...(store.overview?.silos ?? []).map((e): [string, string] => [e.silo.slug, e.silo.name])]} />
                {#if owner[i.id] && !fits(i, owner[i.id])}<span class="warn t-warn"><Icon name="alert" size={15} />Not a website of this silo</span>{/if}
              </div>
            </li>
          {/each}
        </ul>
        <div><Btn kind="primary" disabled={!moved} onclick={saveOwners}>Save choices</Btn></div>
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
            <ul class="find">
              {#each findings as f, i (i)}
                {@const l = level(f.level)}
                <li>
                  <Pill tone={l[0]} icon={l[1]} text={l[2]} />
                  <div class="grow">{#if f.where}<b>{f.where}: </b>{/if}{f.text}{#if f.fix}<br /><span class="soft small">“Apply settings” fixes this.</span>{/if}</div>
                </li>
              {/each}
            </ul>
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
  .own li {
    display: flex;
    flex-wrap: wrap;
    gap: 0.5rem 1rem;
    align-items: center;
    padding: 0.6rem 0;
    border-bottom: 1px solid var(--line);
  }
  .own .grow {
    flex-basis: 12rem;
  }
  .own li:last-child,
  .find li:last-child {
    border-bottom: 0;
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
  .find li {
    display: flex;
    gap: 0.75rem;
    align-items: flex-start;
    padding: 0.6rem 0;
    border-bottom: 1px solid var(--line);
  }
  .dots {
    list-style: disc;
    padding-left: 1.1rem;
  }
  @media (max-width: 640px) {
    .sel {
      flex: 1 1 100%;
    }
    .find li {
      flex-direction: column;
      gap: 0.35rem;
    }
  }
</style>
