<script lang="ts">
  import { api } from '../lib/api';
  import { said } from '../lib/store.svelte';
  import type { ProwlarrStatus } from '../lib/types';
  import Btn from '../ui/Btn.svelte';
  import CopyRow from '../ui/CopyRow.svelte';
  import Notice from '../ui/Notice.svelte';
  import Pill from '../ui/Pill.svelte';
  import Text from '../ui/Text.svelte';

  interface Props {
    /** null while it is still being asked. */
    p: ProwlarrStatus | null;
    badUrl: (u: string) => string;
    /** TIM changed something in Prowlarr. */
    onchange: () => Promise<unknown>;
    /** Another Prowlarr is used from now on. */
    onother: () => Promise<unknown>;
  }
  let { p, badUrl, onchange, onother }: Props = $props();

  let result = $state.raw<{ changes: string[]; problem: string } | null>(null);
  let other = $state(false);
  let url = $state('');
  let key = $state('');

  async function setup() {
    result = null;
    try {
      result = await api.prowlarrSetup();
    } finally {
      await onchange();
    }
  }

  async function save() {
    // The apps are left out, so they stay as they are.
    await api.saveArr({ prowlarr: { url: url.trim(), key: key.trim() } });
    said('Saved');
    await onother();
  }
</script>

<section class="card stack">
  <div class="row between">
    <div>
      <h2>Prowlarr is set up by itself</h2>
      <p class="soft">TIM brought its own Prowlarr and keeps its settings right. You don’t need to fill in anything.</p>
    </div>
    {#if p}<Pill tone={p.ready ? 'ok' : p.problem ? 'warn' : 'busy'} icon={p.ready ? 'check' : p.problem ? 'alert' : 'spinner'} text={p.ready ? 'Ready' : p.problem ? 'Not ready' : 'Setting up'} />{/if}
  </div>

  {#if p?.problem}<Notice tone="warn" title={p.ready ? 'Something is wrong' : 'Prowlarr is not ready'}><p>{p.problem}</p><p>TIM tries again every few minutes.</p></Notice>{/if}

  {#if p && !p.ready && !p.problem}<p class="soft">The first time can take a few minutes.</p>{/if}

  {#if p?.own_login && p.page_pass}
    <div>
      <h3>Login for Prowlarr’s own page</h3>
      <p class="soft small">TIM made this login. You rarely need that page.</p>
      <CopyRow label="User name" value={p.page_user} />
      <CopyRow label="Password" value={p.page_pass} secret />
    </div>
  {:else if p?.ready && !p.own_login}
    <p class="soft">Prowlarr’s own page uses the login you chose there. TIM does not know it.</p>
  {/if}

  <div class="row">
    <Btn icon="refresh" onclick={setup}>Set up again</Btn>
    <button type="button" class="btn quiet" aria-expanded={other} onclick={() => (other = !other)}>Use another Prowlarr</button>
  </div>

  <div class="stack live" aria-live="polite">
    {#if result}
      {#if result.problem}<Notice tone="bad" title="It did not work">{result.problem}</Notice>{/if}
      {#if result.changes.length}
        <Notice tone="ok" title="Changed"><ul class="dots">{#each result.changes as c, i (i)}<li>{c}</li>{/each}</ul></Notice>
      {:else if !result.problem}<Notice tone="ok">Everything was already right. Nothing changed.</Notice>{/if}
    {/if}
  </div>

  {#if other}
    <fieldset class="stack tight">
      <legend>Another Prowlarr</legend>
      <p class="hint">TIM then stops setting up its own one. Your trackers are not moved. You find the API key (its own password) in Prowlarr under Settings, General.</p>
      <div class="two">
        <Text label="Address" mono bind:value={url} placeholder="http://name:9696" error={badUrl(url)} />
        <Text label="API key" secret mono bind:value={key} />
      </div>
      <div><Btn kind="primary" disabled={!url.trim() || !!badUrl(url.trim()) || !key.trim()} onclick={save}>Use this Prowlarr</Btn></div>
    </fieldset>
  {/if}
</section>

<style>
  .live:empty {
    margin-top: -1rem;
  }
  h3 {
    margin-bottom: 0.25rem;
  }
  .dots {
    list-style: disc;
    padding-left: 1.1rem;
  }
</style>
