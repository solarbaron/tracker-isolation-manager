<script lang="ts">
  import { tick, untrack } from 'svelte';
  import { api, message } from '../lib/api';
  import { link } from '../lib/router.svelte';
  import { store } from '../lib/store.svelte';
  import { findDefinitions, fits, hostOf, plain, readValues, shownFields, startValues, urlProblem, type Values } from '../lib/trackers';
  import type { Added, Definition, Entry, Field } from '../lib/types';
  import FieldBox from '../forms/FieldBox.svelte';
  import Btn from '../ui/Btn.svelte';
  import Choice from '../ui/Choice.svelte';
  import Findings from '../ui/Findings.svelte';
  import Loading from '../ui/Loading.svelte';
  import Notice from '../ui/Notice.svelte';
  import Pill from '../ui/Pill.svelte';
  import Text from '../ui/Text.svelte';

  interface Props {
    e: Entry;
    onadded: () => unknown;
    onclose: () => void;
  }
  let { e, onadded, onclose }: Props = $props();

  const SHOWN = 20;
  const silo = $derived(e.silo);
  const silos = $derived((store.overview?.silos ?? []).map((x) => x.silo));
  const running = $derived(e.state.phase === 'running');

  let list = $state.raw<Definition[] | null>(null);
  let error = $state('');
  let find = $state('');

  // What was picked, and what is typed for it.
  let def = $state.raw<Definition | null>(null);
  let fields = $state.raw<Field[]>([]);
  let name = $state('');
  let url = $state('');
  let values = $state<Values>({});
  let bad = $state<Record<string, string>>({});
  let more = $state(false);
  let done = $state.raw<Added | null>(null);
  let head = $state<HTMLElement>();

  async function load() {
    error = '';
    try {
      list = await api.definitions();
    } catch (x) {
      error = message(x);
    }
  }
  untrack(load);

  const found = $derived(findDefinitions(list ?? [], find, silo, silos));
  const good = $derived((def?.urls ?? []).filter((u) => !urlProblem(u, silo, silos)));
  const wrong = $derived((def?.urls ?? []).filter((u) => !good.includes(u)));
  const possible = $derived(good.length > 0 || !def?.urls.length);
  const shown = $derived(shownFields(fields));

  async function toHead() {
    await tick();
    head?.focus({ preventScroll: true });
    head?.scrollIntoView({ block: 'nearest' });
  }

  async function pick(d: Definition) {
    const r = await api.definition(d.id);
    def = { ...d, ...r.definition, id: d.id, urls: r.definition.urls.length ? r.definition.urls : d.urls };
    fields = r.fields;
    name = def.name;
    url = good[0] ?? '';
    values = startValues(fields);
    bad = {};
    error = '';
    more = false;
    await toHead();
  }

  function back() {
    def = null;
    // Forget the login that was typed.
    values = {};
    fields = [];
    error = '';
    return toHead();
  }

  async function add() {
    if (!def) return;
    error = '';
    const r = readValues(fields, $state.snapshot(values));
    const b = { ...r.bad };
    const u = url.trim();
    if (!name.trim()) b[' name'] = 'Give it a name.';
    const p = urlProblem(u, silo, silos);
    if (p) b[' url'] = u ? p : 'Fill in the tracker’s address.';
    bad = b;
    if (Object.keys(b).length) {
      if (shown.some((f) => f.advanced && b[f.name])) more = true;
      await tick();
      document.querySelector<HTMLElement>('[aria-invalid="true"]')?.focus();
      return;
    }
    try {
      done = await api.addTracker(silo.slug, { definition: def.id, name: name.trim(), url: u, fields: r.fields });
      values = {};
      fields = [];
      await toHead();
      await onadded();
    } catch (x) {
      error = message(x);
    }
  }

  const PRIVACY: Record<string, string> = { private: 'Private', semiprivate: 'Half private', 'semi-private': 'Half private' };
  const privacy = (p: string) => PRIVACY[p.toLowerCase()] ?? p;
</script>

<h2 tabindex="-1" bind:this={head}>{done ? `${done.tracker.name || name} was added` : def ? `Add ${def.name}` : 'Add a tracker'}</h2>

{#if done}
  <div class="stack" role="status">
    {#if done.enabled}<Notice tone="ok" title="It is on">Prowlarr now searches it through this silo.</Notice>
    {:else}<Notice tone="warn" title="It is still off">{done.note || 'You can turn it on in the list when the silo runs.'}</Notice>{/if}
    {#if done.enabled && done.note}<p>{done.note}</p>{/if}
    {#if done.tracker.problem}<Notice tone="bad">{done.tracker.problem}</Notice>{/if}
    {#if done.findings.length}<Findings findings={done.findings} />{/if}
  </div>
  <div class="row">
    <Btn kind="primary" onclick={onclose}>Done</Btn>
    <Btn icon="plus" onclick={() => { done = null; return back(); }}>Add another</Btn>
  </div>
{:else if def}
  {#if !running}<Notice tone="info">The silo is not running. You can add the tracker now. TIM turns it on when the silo runs.</Notice>{/if}
  <div class="stack tight">
    {#if good.length}
      <Choice legend="Address of the tracker" hint="Only addresses that belong to this silo can be used." bind:value={url} options={good.map((u) => ({ value: u, label: u }))} />
      {#if bad[' url']}<span class="err">{bad[' url']}</span>{/if}
    {:else if def.urls.length}
      <!-- Prowlarr only takes an address from its list, so there is nothing to type. -->
      <Notice tone="warn" title="It can’t be added to this silo">
        <p>None of its addresses belongs to this silo, which is for {silo.domains.join(', ')}. Did you pick the right tracker?</p>
        <p>If one of the addresses below is really this tracker, add its name under <a href={link('silo', silo.slug, 'settings')}>Settings</a> first.</p>
      </Notice>
    {:else}
      <Text label="Address of the tracker" mono inputmode="url" bind:value={url} placeholder="https://{silo.domains[0] ?? 'tracker.example'}/" maxlength={300} error={bad[' url']} hint="Type it yourself. It must belong to this silo: {silo.domains.join(', ')}." />
    {/if}
    {#if wrong.length}
      <details open={!good.length}>
        <summary>{wrong.length === 1 ? 'One address' : `${wrong.length} addresses`} can’t be used</summary>
        <ul class="wrong">{#each wrong as u (u)}<li><span class="mono break">{u}</span><span class="soft small">{urlProblem(u, silo, silos)}</span></li>{/each}</ul>
      </details>
    {/if}
  </div>
  {#if possible}
    <div class="two">
      <Text label="Name in Prowlarr" bind:value={name} maxlength={60} error={bad[' name']} hint="Two trackers can’t have the same name." />
    </div>
    {#if shown.some((f) => !f.advanced)}
      <fieldset>
        <legend>Login and options</legend>
        <p class="hint gap">This goes to Prowlarr and from there only to the tracker. TIM does not keep it.</p>
        <div class="two">{#each shown.filter((f) => !f.advanced) as f (f.name)}<FieldBox {f} bind:value={values[f.name]} error={bad[f.name]} />{/each}</div>
      </fieldset>
    {/if}
    {#if shown.some((f) => f.advanced)}
      <details bind:open={more}>
        <summary>More options</summary>
        <div class="two gaptop">{#each shown.filter((f) => f.advanced) as f (f.name)}<FieldBox {f} bind:value={values[f.name]} error={bad[f.name]} />{/each}</div>
      </details>
    {/if}
  {/if}
  {#if error}<Notice tone="bad" title="It was not added" live>{error}</Notice>{/if}
  <div class="row between">
    <div class="row">
      <Btn icon="back" onclick={back}>Pick another</Btn>
      {#if possible}<Btn kind="primary" icon="plus" onclick={add}>Add tracker</Btn>{/if}
    </div>
    <Btn kind="quiet" onclick={onclose}>Cancel</Btn>
  </div>
{:else}
  {#if error}
    <Notice tone="warn" live><p>{error}</p><p>Look at <a href={link('connections')}>Connections</a> to see if Prowlarr works.</p></Notice>
    <div class="row"><Btn icon="refresh" onclick={load}>Try again</Btn><Btn kind="quiet" onclick={onclose}>Cancel</Btn></div>
  {:else if !list}<Loading text="Asking Prowlarr which trackers it knows…" />
  {:else}
    <Text label="Search by name" bind:value={find} placeholder="Name or website" maxlength={80} hint="The list comes from your Prowlarr. What you type here is not sent anywhere." />
    <div class="stack tight">
      <p class="soft small" role="status">
        {#if !find.trim()}{found.length ? 'These belong to this silo:' : `Prowlarr knows no tracker with the website name ${silo.domains.join(' or ')}. Search by name.`}
        {:else if !found.length}Nothing found.
        {:else if found.length > SHOWN}{found.length} found. The first {SHOWN} are shown. Type more to find yours.
        {:else}{found.length} found.{/if}
      </p>
      <ul class="defs">
        {#each found.slice(0, SHOWN) as d (d.id)}
          <li>
            <div class="grow what">
              <b>{d.name}</b> <span class="soft small">{[privacy(d.privacy), d.language].filter(Boolean).join(', ')}</span>
              {#if d.description}<br /><span class="soft small">{plain(d.description)}</span>{/if}
              {#if d.urls.length}<br /><span class="soft small mono break">{[...new Set(d.urls.map(hostOf))].filter(Boolean).slice(0, 4).join(', ')}</span>{/if}
            </div>
            {#if fits(d, silo, silos)}<Pill tone="ok" icon="check" text="Fits this silo" />{/if}
            <Btn small label="Choose {d.name}" onclick={() => pick(d)}>Choose</Btn>
          </li>
        {/each}
      </ul>
    </div>
    <div><Btn kind="quiet" onclick={onclose}>Cancel</Btn></div>
  {/if}
{/if}

<style>
  h2:focus {
    outline: none;
  }
  .gap {
    margin-bottom: 0.5rem;
  }
  .gaptop {
    padding-top: 0.75rem;
  }
  summary {
    cursor: pointer;
    font-weight: 600;
    color: var(--accent);
    padding: 0.35rem 0;
  }
  .defs li {
    display: flex;
    flex-wrap: wrap;
    gap: 0.5rem 1rem;
    align-items: center;
    padding: 0.6rem 0;
    border-bottom: 1px solid var(--line);
  }
  .defs li:last-child {
    border-bottom: 0;
  }
  .what {
    flex-basis: 14rem;
  }
  .wrong li {
    display: flex;
    flex-direction: column;
    padding: 0.4rem 0;
  }
</style>
