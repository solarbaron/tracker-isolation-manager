<script lang="ts">
  import { SvelteSet } from 'svelte/reactivity';
  import { api, ApiError, message } from '../lib/api';
  import { bytes, dateTime, duration, percent, plural, ratio, speed } from '../lib/format';
  import { poll } from '../lib/poll';
  import { ask, oops, said } from '../lib/store.svelte';
  import { torrentWords } from '../lib/words';
  import type { Entry, Torrent } from '../lib/types';
  import Btn from '../ui/Btn.svelte';
  import Empty from '../ui/Empty.svelte';
  import Icon from '../ui/Icon.svelte';
  import Loading from '../ui/Loading.svelte';
  import Modal from '../ui/Modal.svelte';
  import Notice from '../ui/Notice.svelte';
  import Pick from '../ui/Pick.svelte';
  import Text from '../ui/Text.svelte';
  import Toggle from '../ui/Toggle.svelte';

  let { e }: { e: Entry } = $props();
  // The page is rebuilt for another silo, so the slug never changes here.
  const slug = $derived(e.silo.slug);

  let list = $state.raw<Torrent[] | null>(null);
  let trouble = $state('');
  async function load() {
    try {
      list = await api.torrents(slug);
      trouble = '';
    } catch (x) {
      trouble = message(x);
    }
  }
  $effect(() => poll(load));

  // ---- search, filter, sort ----
  type Key = 'name' | 'size' | 'progress' | 'ratio' | 'up_speed' | 'down_speed' | 'added_on' | 'seed_time';
  const SORTS: [string, string][] = [
    ['added_on', 'Newest first'], ['name', 'Name'], ['size', 'Size'], ['progress', 'Progress'], ['ratio', 'Ratio'],
    ['up_speed', 'Upload speed'], ['down_speed', 'Download speed'], ['seed_time', 'Seed time'],
  ];
  let sort = $state<string>('added_on');
  let reverse = $state(true);
  let find = $state('');
  let show = $state('all');
  let limit = $state(100);
  const picked = new SvelteSet<string>();

  const FILTERS: Record<string, (t: Torrent) => boolean> = {
    all: () => true,
    down: (t) => t.progress < 1,
    seed: (t) => t.progress >= 1,
    active: (t) => t.up_speed > 0 || t.down_speed > 0,
    paused: (t) => /^(paused|stopped)/.test(t.state),
    owes: (t) => t.owes_seed,
    trouble: (t) => /^(error|missingFiles)$/.test(t.state),
  };
  const filterOptions: [string, string][] = [
    ['all', 'All'], ['active', 'Busy now'], ['down', 'Not finished'], ['seed', 'Finished'], ['owes', 'Must keep seeding'], ['paused', 'Paused'], ['trouble', 'With a problem'],
  ];

  const rows = $derived.by(() => {
    const words = find.toLowerCase().split(/\s+/).filter(Boolean);
    const out = (list ?? []).filter((t) => {
      const hay = (t.name + ' ' + t.category).toLowerCase();
      return FILTERS[show](t) && words.every((w) => hay.includes(w));
    });
    const k = sort as Key;
    out.sort((a, b) => (k === 'name' ? a.name.localeCompare(b.name, undefined, { numeric: true }) : a[k] - b[k]) || a.hash.localeCompare(b.hash));
    if (reverse) out.reverse();
    return out;
  });
  const visible = $derived(rows.slice(0, limit));
  const chosen = $derived((list ?? []).filter((t) => picked.has(t.hash)));
  const categories = $derived([...new Set((list ?? []).map((t) => t.category).filter(Boolean))].sort());

  function by(k: Key) {
    if (sort === k) reverse = !reverse;
    else {
      sort = k;
      reverse = k !== 'name';
    }
  }
  const ariaSort = (k: Key) => (sort === k ? (reverse ? 'descending' : 'ascending') : 'none');

  // ---- actions ----
  const SAID: Record<string, string> = { pause: 'Paused', resume: 'Started', recheck: 'Checking' };
  async function act(ts: Torrent[], action: 'pause' | 'resume' | 'recheck') {
    if (action === 'recheck' && ts.length > 20) {
      const yes = await ask({ title: `Check ${ts.length} torrents?`, text: ['Every byte is read again. That can keep the disks busy for hours.'], yes: 'Check them' });
      if (!yes) return;
    }
    let done = 0;
    for (const t of ts) {
      try {
        await api.torrentAct(slug, t.hash, action);
        done++;
      } catch (x) {
        oops(x);
        break;
      }
    }
    if (done) said(`${SAID[action]}: ${done === 1 ? ts[0].name : plural(done, 'torrent')}`);
    picked.clear();
    await load();
  }

  let removing = $state.raw<Torrent[]>([]);
  let delFiles = $state(false);
  let delForce = $state(false);
  let delError = $state('');
  const owing = $derived(removing.filter((t) => t.owes_seed));
  // The server may know about seed time that this list does not show yet.
  let refused = $state(false);
  const mustForce = $derived(owing.length > 0 || refused);
  function remove(ts: Torrent[]) {
    removing = ts;
    delFiles = false;
    delForce = false;
    delError = '';
    refused = false;
  }
  async function reallyRemove() {
    let done = 0;
    delError = '';
    for (const t of [...removing]) {
      try {
        await api.torrentDelete(slug, t.hash, delFiles, delForce);
        done++;
        removing = removing.filter((x) => x !== t);
        picked.delete(t.hash);
      } catch (x) {
        if (x instanceof ApiError && x.status === 409) refused = true;
        delError = message(x);
        break;
      }
    }
    if (done) said(`Deleted ${plural(done, 'torrent')}`);
    await load();
  }

  // ---- adding ----
  let category = $state('');
  let over = $state(false);
  let adding = $state(0);
  let results = $state<{ name: string; ok: boolean; text: string }[]>([]);
  let picker: HTMLInputElement;

  async function add(files: File[]) {
    results = [];
    adding = files.length;
    for (const f of files) {
      try {
        if (!/\.torrent$/i.test(f.name)) throw new Error('This is not a .torrent file.');
        await api.upload(slug, f, category.trim());
        results.push({ name: f.name, ok: true, text: 'Added' });
      } catch (x) {
        results.push({ name: f.name, ok: false, text: message(x) });
      }
      adding--;
    }
    adding = 0;
    await load();
  }
  function drop(ev: DragEvent) {
    ev.preventDefault();
    over = false;
    const files = [...(ev.dataTransfer?.files ?? [])];
    if (files.length) add(files);
  }
</script>

<div class="stack">
  <section
    class="card add"
    class:over
    aria-label="Add torrents"
    ondragover={(ev) => { ev.preventDefault(); over = true; }}
    ondragleave={() => (over = false)}
    ondrop={drop}
  >
    <div class="grow">
      <h2>Add torrents</h2>
      <p class="soft">Choose .torrent files, or drop them here. Files that belong to another tracker are refused.</p>
    </div>
    <div class="cat"><Text label="Category (optional)" bind:value={category} list={categories} maxlength={60} /></div>
    <div>
      <Btn kind="primary" icon="plus" busy={adding > 0} onclick={() => picker.click()}>Choose files</Btn>
      <input bind:this={picker} class="offscreen" type="file" tabindex="-1" aria-hidden="true" multiple accept=".torrent,application/x-bittorrent" onchange={() => { const f = [...(picker.files ?? [])]; picker.value = ''; if (f.length) add(f); }} />
    </div>
    {#if results.length}
      <ul class="results" role="status">
        {#each results as r, i (i)}
          <li class="t-{r.ok ? 'ok' : 'bad'}"><span class="tone"><Icon name={r.ok ? 'check' : 'x'} size={16} /></span><span class="break">{r.name}: <b>{r.text}</b></span></li>
        {/each}
      </ul>
    {/if}
  </section>

  {#if trouble}<Notice tone="warn">{trouble}</Notice>{/if}

  {#if !list}
    {#if !trouble}<Loading text="Asking the torrent client…" />{/if}
  {:else if !list.length}
    <div class="card"><Empty icon="file" title="No torrents yet"><p>Add a .torrent file above.</p></Empty></div>
  {:else}
    <div class="tools">
      <div class="search"><Text label="Search" bind:value={find} /></div>
      <Pick label="Show" bind:value={show} options={filterOptions} />
      <div class="phone"><Pick label="Sort by" bind:value={sort} options={SORTS} onchange={() => (reverse = sort !== 'name')} /></div>
    </div>

    {#if chosen.length}
      <div class="bulk row" role="group" aria-label="Chosen torrents">
        <b>{chosen.length} chosen</b>
        <Btn small icon="pause" onclick={() => act(chosen, 'pause')}>Pause</Btn>
        <Btn small icon="play" onclick={() => act(chosen, 'resume')}>Start</Btn>
        <Btn small icon="refresh" onclick={() => act(chosen, 'recheck')}>Check files</Btn>
        <Btn small icon="trash" onclick={() => remove(chosen)}>Delete…</Btn>
        <Btn small kind="quiet" onclick={() => picked.clear()}>Choose none</Btn>
      </div>
    {/if}

    <p class="soft small" aria-live="polite">{plural(rows.length, 'torrent')}{rows.length !== list.length ? ` of ${list.length}` : ''}</p>

    <div class="card flush">
      <table>
        <thead>
          <tr>
            <th class="chk"><input type="checkbox" aria-label="Choose all shown" checked={visible.length > 0 && visible.every((t) => picked.has(t.hash))} onchange={(ev) => { for (const t of visible) if (ev.currentTarget.checked) picked.add(t.hash); else picked.delete(t.hash); }} /></th>
            {#each [['name', 'Name'], ['size', 'Size'], ['progress', 'Status'], ['ratio', 'Ratio'], ['up_speed', 'Speed'], ['seed_time', 'Seed time'], ['added_on', 'Added']] as [k, text] (k)}
              <th aria-sort={ariaSort(k as Key)} class="c-{k}"><button type="button" onclick={() => by(k as Key)}>{text}{#if sort === k}<Icon name={reverse ? 'down' : 'up'} size={13} />{/if}</button></th>
            {/each}
            <th><span class="offscreen">Actions</span></th>
          </tr>
        </thead>
        <tbody>
          {#each visible as t (t.hash)}
            {@const w = torrentWords(t.state)}
            {@const paused = /^(paused|stopped)/.test(t.state)}
            <tr class:picked={picked.has(t.hash)}>
              <td class="chk"><input type="checkbox" aria-label="Choose {t.name}" checked={picked.has(t.hash)} onchange={(ev) => (ev.currentTarget.checked ? picked.add(t.hash) : picked.delete(t.hash))} /></td>
              <td class="c-name">
                <span class="break">{t.name}</span>
                <span class="tags small">{#if t.category}<span class="soft">{t.category}</span>{/if}{#if t.owes_seed}<span class="owes t-warn"><Icon name="clock" size={14} />must keep seeding</span>{/if}</span>
              </td>
              <td class="num nowrap c-size">{bytes(t.size)}</td>
              <td class="c-progress">
                <span class="tone t-{w.tone} status"><Icon name={w.icon} size={15} />{w.word}</span>
                {#if t.progress < 1}<span class="num small">{percent(t.progress)}</span><progress max="1" value={t.progress} aria-label="Progress of {t.name}"></progress>{/if}
              </td>
              <td class="num c-ratio"><span class="tag">Ratio </span>{ratio(t.ratio)}</td>
              <td class="num nowrap small c-up_speed">
                {#if t.down_speed}<span>↓ {speed(t.down_speed)}</span>{/if}
                {#if t.up_speed}<span>↑ {speed(t.up_speed)}</span>{/if}
                {#if !t.up_speed && !t.down_speed}<span class="soft">–</span>{/if}
              </td>
              <td class="num nowrap small c-seed_time"><span class="tag">Seeded </span>{duration(t.seed_time)}</td>
              <td class="nowrap small soft c-added_on">{dateTime(new Date(t.added_on * 1000).toISOString())}</td>
              <td class="acts">
                {#if paused}<Btn kind="quiet" icon="play" label="Start {t.name}" onclick={() => act([t], 'resume')} />
                {:else}<Btn kind="quiet" icon="pause" label="Pause {t.name}" onclick={() => act([t], 'pause')} />{/if}
                <Btn kind="quiet" icon="refresh" label="Check files of {t.name}" onclick={() => act([t], 'recheck')} />
                <Btn kind="quiet" icon="trash" label="Delete {t.name}" onclick={() => remove([t])} />
              </td>
            </tr>
          {:else}
            <tr><td colspan="9" class="soft">Nothing matches.</td></tr>
          {/each}
        </tbody>
      </table>
    </div>
    {#if rows.length > limit}<div><Btn onclick={() => { limit += 200; }}>Show more ({rows.length - limit} left)</Btn></div>{/if}
  {/if}
</div>

{#if removing.length}
  <Modal title={removing.length === 1 ? 'Delete this torrent?' : `Delete ${removing.length} torrents?`} onclose={() => (removing = [])}>
    {#if removing.length === 1}<p class="break"><b>{removing[0].name}</b></p>{/if}
    {#if mustForce}
      <Notice tone="bad" title={removing.length === 1 ? 'You still owe seed time' : `You still owe seed time on ${owing.length || 'some'} of them`}>
        Deleting now can count as a “hit and run”. The tracker may warn or ban you.
      </Notice>
      <label class="row nw"><input type="checkbox" bind:checked={delForce} /> <span>Delete anyway. I know the risk.</span></label>
    {/if}
    <Toggle label="Also delete the downloaded files" bind:checked={delFiles} hint={delFiles ? 'There is no backup. Files that also exist in your library stay there.' : 'The files stay on the disk.'} />
    {#if delError}<Notice tone="bad" live>{delError}</Notice>{/if}
    {#snippet actions()}
      <Btn onclick={() => (removing = [])}>Keep</Btn>
      <Btn kind="danger" icon="trash" disabled={mustForce && !delForce} onclick={reallyRemove}>{delFiles ? 'Delete torrent and files' : 'Delete torrent'}</Btn>
    {/snippet}
  </Modal>
{/if}

<style>
  .add {
    display: flex;
    flex-wrap: wrap;
    gap: 1rem;
    align-items: flex-end;
  }
  .add > .grow {
    flex: 1 1 18rem;
    align-self: center;
  }
  .add.over {
    border-color: var(--accent);
    background: var(--accent-soft);
  }
  .cat {
    width: 12rem;
  }
  .results {
    flex-basis: 100%;
    display: flex;
    flex-direction: column;
    gap: 0.35rem;
  }
  .results li {
    display: flex;
    gap: 0.5rem;
  }
  .results .tone {
    padding-top: 0.25rem;
  }
  .tools {
    display: grid;
    grid-template-columns: minmax(0, 1fr) 13rem;
    gap: 0.75rem;
  }
  .phone {
    display: none;
  }
  .bulk {
    position: sticky;
    top: 0.5rem;
    z-index: 5;
    padding: 0.5rem 0.75rem;
    border-radius: var(--r2);
    background: var(--accent-soft);
    border: 1px solid var(--accent);
  }
  .flush {
    padding: 0;
    overflow-x: auto;
  }
  th button {
    display: inline-flex;
    align-items: center;
    gap: 0.25rem;
    border: 0;
    background: none;
    padding: 0.2rem 0;
    font: inherit;
    color: inherit;
    cursor: pointer;
    white-space: nowrap;
  }
  th button:hover {
    color: var(--ink);
    text-decoration: underline;
  }
  .chk {
    width: 2.5rem;
  }
  .chk input {
    margin-top: 0.25rem;
  }
  tr.picked {
    background: var(--accent-soft);
  }
  .c-name {
    min-width: 14rem;
  }
  .tags {
    display: flex;
    flex-wrap: wrap;
    gap: 0.6rem;
  }
  .owes {
    display: inline-flex;
    align-items: center;
    gap: 0.25rem;
    color: var(--fg);
    font-weight: 600;
  }
  .status {
    display: flex;
    align-items: flex-start;
    gap: 0.35rem;
    font-weight: 600;
    font-size: 0.9375rem;
  }
  .status :global(svg) {
    margin-top: 0.25rem;
  }
  .c-progress {
    min-width: 8.5rem;
  }
  .c-up_speed span {
    display: block;
  }
  .tag {
    display: none;
  }
  .acts {
    white-space: nowrap;
    padding-block: 0.25rem;
  }
  .acts :global(.btn) {
    width: 2.125rem;
  }
  .nw {
    flex-wrap: nowrap;
    align-items: flex-start;
  }
  @media (min-width: 861px) and (max-width: 1250px) {
    .c-added_on {
      display: none;
    }
  }
  @media (min-width: 861px) and (max-width: 1080px) {
    .c-seed_time {
      display: none;
    }
  }
  @media (max-width: 860px) {
    .cat {
      flex: 1 1 100%;
      width: auto;
    }
    .tools {
      grid-template-columns: 1fr 1fr;
    }
    .search {
      grid-column: 1 / -1;
    }
    .phone {
      display: block;
    }
    .bulk {
      top: 4.25rem;
    }
    thead {
      display: none;
    }
    table,
    tbody {
      display: block;
    }
    tr {
      display: grid;
      grid-template-columns: 2rem 1fr 1fr;
      gap: 0.15rem 0.75rem;
      padding: 0.9rem 1rem;
      border-bottom: 1px solid var(--line);
    }
    td {
      padding: 0;
      border: 0;
    }
    .chk {
      width: auto;
      grid-row: 1 / span 4;
    }
    .chk input {
      width: 1.375rem;
      height: 1.375rem;
    }
    .c-name,
    .c-progress {
      grid-column: 2 / -1;
      min-width: 0;
      font-weight: 600;
    }
    .c-name .tags {
      font-weight: 400;
    }
    .c-size,
    .c-ratio,
    .c-up_speed,
    .c-seed_time {
      font-size: 0.875rem;
      color: var(--ink2);
    }
    .c-added_on {
      display: none;
    }
    .tag {
      display: inline;
    }
    .acts {
      grid-column: 2 / -1;
      display: flex;
      gap: 0.25rem;
      margin-left: -0.6rem;
    }
    .acts :global(.btn) {
      width: 2.75rem;
    }
  }
</style>
