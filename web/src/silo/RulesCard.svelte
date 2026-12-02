<script lang="ts">
  import { untrack } from 'svelte';
  import { api, toInput } from '../lib/api';
  import { date, duration, ago } from '../lib/format';
  import { said, store } from '../lib/store.svelte';
  import RulesForm from '../forms/RulesForm.svelte';
  import type { Entry, Rules, YesNo } from '../lib/types';
  import Btn from '../ui/Btn.svelte';
  import Pill from '../ui/Pill.svelte';

  let { e }: { e: Entry } = $props();
  let edit = $state(false);
  let draft = $state<Rules>(untrack(() => ({ ...e.silo.rules })));
  const r = $derived(e.silo.rules);

  async function save(rules: Rules, text: string) {
    store.put(await api.updateSilo(e.silo.slug, { ...toInput(e.silo), rules }));
    edit = false;
    said(text);
  }
  const ynu: Record<YesNo, [string, string, string]> = {
    yes: ['ok', 'check', 'Yes'],
    no: ['bad', 'x', 'No'],
    unknown: ['warn', 'info', 'Not filled in'],
  };
  const seed = $derived(
    [r.min_seed_hours ? `${duration(r.min_seed_hours * 3600)}` : '', r.min_ratio ? `ratio ${r.min_ratio}` : ''].filter(Boolean).join(', and ') || 'No rule',
  );
</script>

{#snippet answer(v: YesNo)}<Pill tone={ynu[v][0]} icon={ynu[v][1]} text={ynu[v][2]} />{/snippet}

<section class="card stack">
  {#if edit}
    <h2>Edit rules</h2>
    <RulesForm bind:rules={draft} />
    <div class="row">
      <Btn kind="primary" onclick={() => save($state.snapshot(draft), 'Rules saved')}>Save rules</Btn>
      <Btn onclick={() => (edit = false)}>Cancel</Btn>
    </div>
  {:else}
    <div class="row between">
      <div><h2>Rules of this tracker</h2><p class="soft">Copied by you from the tracker’s rules page. TIM warns you with these.</p></div>
      <Btn small onclick={() => { draft = { ...r }; edit = true; }}>Edit</Btn>
    </div>
    <dl class="facts">
      <dt>VPN for torrents</dt>
      <dd>{@render answer(r.vpn_allowed)}</dd>
      <dt>VPN on the website</dt>
      <dd>{@render answer(r.web_vpn_allowed)}</dd>
      <dt>Cross-seeding</dt>
      <dd>{@render answer(r.cross_seed_allowed)}</dd>
      <dt>Keep seeding for</dt>
      <dd>{seed}</dd>
      <dt>Log in every</dt>
      <dd>{r.login_every_days ? `${r.login_every_days} days` : 'No rule'}</dd>
      <dt>Last login</dt>
      <dd>{r.last_login ? `${date(r.last_login)} (${ago(r.last_login)})` : 'Not filled in'}</dd>
      {#if e.silo.web.kind === 'proxy'}
        <dt>Proxy rental ends</dt>
        <dd>{date(r.proxy_expires) || 'Not filled in'}</dd>
      {/if}
      <dt>Torrent programs allowed</dt>
      <dd>{r.allowed_clients || 'Not filled in'}</dd>
      {#if r.notes}
        <dt>Notes</dt>
        <dd class="notes">{r.notes}</dd>
      {/if}
    </dl>
    <div><Btn icon="check" onclick={() => save({ ...r, last_login: new Date().toISOString() }, 'Login date saved')}>I logged in today</Btn></div>
  {/if}
</section>

<style>
  .notes {
    white-space: pre-wrap;
  }
  .facts {
    align-items: center;
  }
</style>
