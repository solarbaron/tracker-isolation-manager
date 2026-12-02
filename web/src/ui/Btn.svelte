<script lang="ts">
  import type { Snippet } from 'svelte';
  import { oops } from '../lib/store.svelte';
  import Icon from './Icon.svelte';

  interface Props {
    /** May return a promise: the button then waits and shows it is busy. */
    onclick?: () => unknown;
    kind?: '' | 'primary' | 'danger' | 'quiet';
    icon?: string;
    label?: string;
    small?: boolean;
    disabled?: boolean;
    busy?: boolean;
    type?: 'button' | 'submit';
    children?: Snippet;
  }
  let { onclick, kind = '', icon, label, small = false, disabled = false, busy = false, type = 'button', children }: Props = $props();
  let working = $state(false);

  async function run() {
    if (!onclick || working) return;
    working = true;
    try {
      await onclick();
    } catch (e) {
      oops(e);
    }
    working = false;
  }
  const on = $derived(busy || working);
</script>

<button {type} class="btn {kind}" class:small class:icon={!children} disabled={disabled || on} aria-busy={on} aria-label={label} title={children ? undefined : label} onclick={run}>
  {#if on}<Icon name="spinner" size={16} />{:else if icon}<Icon name={icon} size={16} />{/if}
  {@render children?.()}
</button>
