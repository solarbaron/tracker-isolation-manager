<script lang="ts">
  import type { Snippet } from 'svelte';
  import Icon from './Icon.svelte';
  let { icon = 'info', title, children }: { icon?: string; title: string; children?: Snippet } = $props();
</script>

<div class="empty">
  <Icon name={icon} size={32} />
  <h2>{title}</h2>
  {@render children?.()}
</div>

<style>
  .empty {
    display: flex;
    flex-direction: column;
    align-items: center;
    gap: 0.6rem;
    text-align: center;
    padding: 2.5rem 1rem;
    color: var(--ink2);
  }
  h2 {
    color: var(--ink);
  }
</style>
