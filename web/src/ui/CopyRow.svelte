<script lang="ts">
  import { copy } from '../lib/copy';
  import { said, toasts } from '../lib/store.svelte';
  import Icon from './Icon.svelte';

  let { label, value, secret = false }: { label: string; value: string | number; secret?: boolean } = $props();
  let shown = $state(false);
  const text = $derived(String(value ?? ''));

  async function doCopy() {
    if (await copy(text)) said(`${label} copied`);
    else toasts.add('bad', 'Copying did not work. Select the text and copy it by hand.');
  }
</script>

<div class="line">
  <span class="label">{label}</span>
  <span class="value mono break" class:soft={!text}>{!text ? '(leave empty)' : secret && !shown ? '••••••••••••' : text}</span>
  <span class="tools">
    {#if secret && text}
      <button type="button" class="btn icon quiet" aria-pressed={shown} aria-label={shown ? `Hide ${label}` : `Show ${label}`} onclick={() => (shown = !shown)}><Icon name={shown ? 'eyeoff' : 'eye'} /></button>
    {/if}
    {#if text}
      <button type="button" class="btn icon quiet" aria-label="Copy {label}" title="Copy" onclick={doCopy}><Icon name="copy" /></button>
    {/if}
  </span>
</div>

<style>
  .line {
    display: grid;
    grid-template-columns: 8.5rem 1fr auto;
    align-items: center;
    gap: 0.5rem;
    min-height: 3rem;
    border-bottom: 1px solid var(--line);
  }
  .line:last-child {
    border-bottom: 0;
  }
  .label {
    color: var(--ink2);
  }
  .tools {
    display: flex;
  }
  @media (max-width: 560px) {
    .line {
      grid-template-columns: 1fr auto;
      padding: 0.4rem 0;
    }
    .label {
      grid-column: 1 / -1;
      font-size: 0.875rem;
    }
  }
</style>
