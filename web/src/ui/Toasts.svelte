<script lang="ts">
  import { toasts } from '../lib/store.svelte';
  import Icon from './Icon.svelte';
</script>

<div class="toasts" role="status" aria-live="polite">
  {#each toasts.list as t (t.id)}
    <div class="toast t-{t.tone}">
      <Icon name={t.tone === 'ok' ? 'check' : 'alert'} />
      <span>{t.text}</span>
      <button type="button" aria-label="Close message" onclick={() => toasts.drop(t.id)}><Icon name="x" size={16} /></button>
    </div>
  {/each}
</div>

<style>
  .toasts {
    position: fixed;
    right: 1rem;
    bottom: 1rem;
    z-index: 50;
    display: flex;
    flex-direction: column;
    gap: 0.5rem;
    max-width: min(26rem, calc(100vw - 2rem));
  }
  .toast {
    display: flex;
    gap: 0.6rem;
    align-items: flex-start;
    padding: 0.7rem 0.6rem 0.7rem 0.85rem;
    border-radius: var(--r2);
    background: var(--surface);
    border: 1px solid var(--fg);
    color: var(--ink);
    box-shadow: 0 8px 30px rgb(0 0 0 / 25%);
  }
  .toast > :global(svg) {
    color: var(--fg);
    margin-top: 0.2rem;
  }
  .toast span {
    flex: 1;
  }
  button {
    border: 0;
    background: none;
    color: var(--ink2);
    padding: 0.25rem;
    cursor: pointer;
  }
  @media (max-width: 860px) {
    .toasts {
      bottom: calc(4.75rem + env(safe-area-inset-bottom));
    }
  }
</style>
