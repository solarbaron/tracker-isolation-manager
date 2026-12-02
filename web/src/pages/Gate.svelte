<script lang="ts">
  import type { Snippet } from 'svelte';
  let { title, children }: { title: string; children: Snippet } = $props();
</script>

<main>
  <div class="card stack">
    <svg viewBox="0 0 32 32" width="48" height="48" aria-hidden="true"><path class="b1" d="M5 14a11 11 0 0 1 22 0v13a2 2 0 0 1-2 2H7a2 2 0 0 1-2-2z" /><path class="b2" d="M5 16.500h22M5 22.500h22" /></svg>
    <h1>{title}</h1>
    {@render children()}
  </div>
</main>

<style>
  main {
    min-height: 100dvh;
    display: grid;
    place-items: center;
    padding: 1rem;
  }
  .card {
    width: min(26rem, 100%);
    padding: 2rem;
  }
  .b1 {
    fill: var(--accent);
  }
  .b2 {
    stroke: var(--surface);
    stroke-width: 2.5;
  }
  @media (max-width: 860px) {
    .card {
      padding: 1.5rem;
    }
  }
</style>
