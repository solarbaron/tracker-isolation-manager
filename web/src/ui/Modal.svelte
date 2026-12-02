<script lang="ts">
  import type { Snippet } from 'svelte';
  interface Props {
    title: string;
    onclose: () => void;
    children: Snippet;
    actions: Snippet;
  }
  let { title, onclose, children, actions }: Props = $props();
  const id = $props.id();

  function open(d: HTMLDialogElement) {
    const back = document.activeElement as HTMLElement | null;
    d.showModal();
    return () => back?.focus();
  }
</script>

<dialog aria-labelledby={id} {@attach open} oncancel={(e) => { e.preventDefault(); onclose(); }} onclick={(e) => { if (e.target === e.currentTarget) onclose(); }}>
  <div class="inner stack">
    <h2 {id}>{title}</h2>
    {@render children()}
    <div class="row end">{@render actions()}</div>
  </div>
</dialog>

<style>
  dialog {
    width: min(32rem, calc(100vw - 2rem));
    max-height: calc(100dvh - 2rem);
    padding: 0;
    border: 1px solid var(--line);
    border-radius: var(--r);
    background: var(--surface);
    color: var(--ink);
    box-shadow: 0 20px 60px rgb(0 0 0 / 35%);
  }
  dialog::backdrop {
    background: rgb(8 18 20 / 55%);
  }
  .inner {
    padding: 1.25rem;
  }
  .end {
    justify-content: flex-end;
    margin-top: 0.25rem;
  }
</style>
