<script lang="ts">
  import { fromDateInput, toDateInput } from '../lib/format';
  import type { Rules } from '../lib/types';
  import Choice from '../ui/Choice.svelte';
  import Notice from '../ui/Notice.svelte';
  import Text from '../ui/Text.svelte';

  let { rules = $bindable() }: { rules: Rules } = $props();

  const ynu = [
    { value: 'yes', label: 'Yes' },
    { value: 'no', label: 'No' },
    { value: 'unknown', label: 'Don’t know yet' },
  ];
</script>

<div class="stack loose">
  <Choice legend="VPN allowed for torrents?" compact bind:value={rules.vpn_allowed} options={ynu} />
  {#if rules.vpn_allowed === 'no'}
    <Notice tone="bad" title="A silo can’t fix this">The tracker will see a VPN address for your torrents. Ask its staff before you go on.</Notice>
  {/if}
  <Choice legend="VPN allowed on the website?" compact bind:value={rules.web_vpn_allowed} options={ynu} />
  {#if rules.web_vpn_allowed === 'no'}
    <Notice tone="info">Use a fixed proxy for this silo’s website.</Notice>
  {/if}
  <Choice
    legend="Cross-seeding allowed?"
    hint="Cross-seeding means: sharing files you already have from another tracker here too."
    compact
    bind:value={rules.cross_seed_allowed}
    options={ynu}
  />
  <div class="two">
    <Text label="Seed at least (hours)" type="number" inputmode="numeric" min={0} max={100000} bind:value={() => rules.min_seed_hours, (v) => (rules.min_seed_hours = Number(v) || 0)} hint="You are warned before you delete a torrent too early. 0 = no rule. 72 hours = 3 days." />
    <Text label="Reach this ratio" type="number" inputmode="decimal" min={0} step="any" bind:value={() => rules.min_ratio, (v) => (rules.min_ratio = Number(v) || 0)} hint="Ratio = uploaded ÷ downloaded. 0 = no rule. If you fill in both, TIM waits for both." />
    <Text label="Log in every (days)" type="number" inputmode="numeric" min={0} bind:value={() => rules.login_every_days, (v) => (rules.login_every_days = Number(v) || 0)} hint="Many trackers delete unused accounts. 0 = no reminder." />
    <Text label="Last login" type="date" bind:value={() => toDateInput(rules.last_login), (v) => (rules.last_login = fromDateInput(String(v ?? '')))} />
    <Text label="Torrent programs allowed" bind:value={rules.allowed_clients} placeholder="qBittorrent 5.x" maxlength={200} />
  </div>
  <Text label="Notes" area bind:value={rules.notes} maxlength={4000} hint="Don’t write passwords here." />
</div>
