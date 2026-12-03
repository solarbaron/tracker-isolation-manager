<script lang="ts">
  // One thing Prowlarr wants to know about a tracker.
  import { isSecret, plain } from '../lib/trackers';
  import type { Field } from '../lib/types';
  import Pick from '../ui/Pick.svelte';
  import Text from '../ui/Text.svelte';
  import Toggle from '../ui/Toggle.svelte';

  let { f, value = $bindable(), error = '' }: { f: Field; value: string | boolean; error?: string } = $props();
  const help = $derived(plain(f.help));
  const label = $derived(plain(f.label));
</script>

{#if f.type === 'info'}
  <div class="info"><b>{label}</b><span class="pre">{[plain(f.value == null ? '' : String(f.value)), help].filter(Boolean).join('\n')}</span></div>
{:else if isSecret(f)}
  <Text {label} hint={help} secret mono bind:value={() => String(value ?? ''), (v) => (value = String(v ?? ''))} {error} />
{:else if f.type === 'checkbox'}
  <Toggle {label} hint={help} bind:checked={() => value === true, (v) => (value = v)} />
{:else if f.type === 'select'}
  <Pick {label} hint={help} {error} options={[...(value === '' ? [['', 'Pick one…'] as [string, string]] : []), ...f.options.map((o, i): [string, string] => [String(i), o.name])]} bind:value={() => String(value ?? ''), (v) => (value = v)} />
{:else}
  <Text {label} hint={help} inputmode={f.type === 'number' ? 'decimal' : undefined} bind:value={() => String(value ?? ''), (v) => (value = String(v ?? ''))} {error} />
{/if}

<style>
  .info {
    grid-column: 1 / -1;
    display: flex;
    flex-direction: column;
    gap: 0.25rem;
    padding: 0.8rem 1rem;
    border-radius: var(--r2);
    background: var(--sunk);
  }
  .pre {
    white-space: pre-line;
    overflow-wrap: anywhere;
  }
</style>
