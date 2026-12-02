<script lang="ts">
  // Radio buttons drawn as cards.
  interface Option {
    value: string;
    label: string;
    hint?: string;
    disabled?: boolean;
  }
  interface Props {
    legend: string;
    value: string;
    options: Option[];
    hint?: string;
    compact?: boolean;
    onchange?: (v: string) => void;
  }
  let { legend, value = $bindable(), options, hint = '', compact = false, onchange }: Props = $props();
  const id = $props.id();
</script>

<fieldset aria-describedby={hint ? id + 'h' : undefined}>
  <legend>{legend}</legend>
  {#if hint}<p class="hint gap" id="{id}h">{hint}</p>{/if}
  <div class="options" class:compact>
    {#each options as o (o.value)}
      <label class:on={value === o.value} class:off={o.disabled}>
        <input type="radio" name={id} value={o.value} bind:group={value} disabled={o.disabled} onchange={() => onchange?.(o.value)} />
        <span class="text"><span class="name">{o.label}</span>{#if o.hint}<span class="hint">{o.hint}</span>{/if}</span>
      </label>
    {/each}
  </div>
</fieldset>

<style>
  .gap {
    margin-bottom: 0.5rem;
  }
  .options {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(min(100%, 14rem), 1fr));
    gap: 0.5rem;
  }
  .options.compact {
    display: flex;
    flex-wrap: wrap;
  }
  label {
    display: flex;
    gap: 0.65rem;
    align-items: flex-start;
    padding: 0.65rem 0.8rem;
    border: 1px solid var(--line2);
    border-radius: var(--r2);
    cursor: pointer;
    background: var(--surface);
  }
  label:hover {
    border-color: var(--ink2);
  }
  label.on {
    border-color: var(--accent);
    box-shadow: inset 0 0 0 1px var(--accent);
    background: var(--accent-soft);
  }
  label.off {
    opacity: 0.6;
    cursor: not-allowed;
  }
  label:has(:focus-visible) {
    outline: 3px solid var(--accent);
    outline-offset: 2px;
  }
  input:focus-visible {
    outline: none;
  }
  input {
    margin-top: 0.2rem;
  }
  .text {
    display: flex;
    flex-direction: column;
    min-width: 0;
  }
  .name {
    font-weight: 600;
  }
</style>
