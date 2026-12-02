<script lang="ts">
  import { splitDomains, validDomain } from '../lib/format';
  import Icon from './Icon.svelte';

  interface Props {
    value: string[];
    error?: string;
  }
  let { value = $bindable(), error = '' }: Props = $props();
  const id = $props.id();
  let text = $state('');
  let bad = $state('');

  /** Adds what is in the box. Returns false if it is not a valid name. */
  export function commit(): boolean {
    const found = splitDomains(text);
    const wrong = found.find((d) => !validDomain(d));
    if (wrong) {
      bad = `“${wrong}” is not a website name. It should look like tracker.example.`;
      return false;
    }
    bad = '';
    value = [...new Set([...value, ...found])];
    text = '';
    return true;
  }

  function key(e: KeyboardEvent) {
    if (e.key === 'Enter' || e.key === ',' || e.key === ' ') {
      if (!text.trim()) return;
      e.preventDefault();
      commit();
    }
  }
</script>

<div class="field">
  <label for={id}>Website names of this tracker</label>
  {#if value.length}
    <ul class="chips" aria-label="Added names">
      {#each value as d (d)}
        <li><span class="mono">{d}</span><button type="button" aria-label="Remove {d}" onclick={() => (value = value.filter((x) => x !== d))}><Icon name="x" size={14} /></button></li>
      {/each}
    </ul>
  {/if}
  <div class="add">
    <input {id} class="mono" bind:value={text} onkeydown={key} placeholder="tracker.example" autocapitalize="off" autocomplete="off" spellcheck="false" inputmode="url" aria-invalid={!!(bad || error)} aria-describedby="{id}h {id}e" />
    <button type="button" class="btn" onclick={commit} disabled={!text.trim()}>Add</button>
  </div>
  <span class="hint" id="{id}h">The website, plus the name inside its torrents if that is different. Sub-names are included: tracker.example also covers www.tracker.example.</span>
  <span class="err" id="{id}e">{bad || error}</span>
</div>

<style>
  .chips {
    display: flex;
    flex-wrap: wrap;
    gap: 0.4rem;
    margin-bottom: 0.25rem;
  }
  li {
    display: inline-flex;
    align-items: center;
    background: var(--accent-soft);
    border-radius: 99px;
    padding-left: 0.75rem;
    max-width: 100%;
    overflow-wrap: anywhere;
  }
  li button {
    border: 0;
    background: none;
    color: inherit;
    padding: 0.5rem 0.65rem 0.5rem 0.4rem;
    cursor: pointer;
  }
  .add {
    display: flex;
    gap: 0.5rem;
  }
  .err:empty {
    display: none;
  }
</style>
