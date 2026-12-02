<script lang="ts">
  import Icon from './Icon.svelte';
  let { tone, icon, text }: { tone: string; icon?: string; text: string } = $props();
</script>

<span class="pill t-{tone}">{#if icon}<Icon name={icon} size={15} />{/if}{text}</span>

<style>
  .pill {
    display: inline-flex;
    align-items: center;
    gap: 0.35rem;
    padding: 0.2rem 0.6rem 0.2rem 0.5rem;
    border-radius: 99px;
    background: var(--bgc);
    color: var(--fg);
    font-size: 0.875rem;
    font-weight: 650;
    line-height: 1.3;
    white-space: nowrap;
  }
</style>
