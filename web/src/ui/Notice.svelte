<script lang="ts">
  import type { Snippet } from 'svelte';
  import Icon from './Icon.svelte';
  let { tone = 'info', title = '', live = false, children }: { tone?: string; title?: string; live?: boolean; children?: Snippet } = $props();
  const icon = $derived(({ ok: 'check', bad: 'shield', warn: 'alert', busy: 'spinner' } as Record<string, string>)[tone] ?? 'info');
</script>

<div class="notice t-{tone}" role={live ? 'alert' : undefined}>
  <Icon name={icon} size={20} />
  <div class="body">
    {#if title}<strong>{title}</strong>{/if}
    {@render children?.()}
  </div>
</div>

<style>
  .notice {
    display: flex;
    gap: 0.75rem;
    padding: 0.8rem 1rem;
    border-radius: var(--r2);
    background: var(--bgc);
    color: var(--ink);
  }
  .notice > :global(svg) {
    color: var(--fg);
    margin-top: 0.1rem;
  }
  .body {
    display: flex;
    flex-direction: column;
    gap: 0.35rem;
    min-width: 0;
    flex: 1;
    align-items: flex-start;
  }
  strong {
    color: var(--fg);
  }
</style>
