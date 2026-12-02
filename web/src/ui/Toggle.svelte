<script lang="ts">
  interface Props {
    label: string;
    checked: boolean;
    hint?: string;
    disabled?: boolean;
    onchange?: (v: boolean) => void;
  }
  let { label, checked = $bindable(), hint = '', disabled = false, onchange }: Props = $props();
  const id = $props.id();
</script>

<div class="toggle">
  <input {id} type="checkbox" role="switch" bind:checked {disabled} aria-describedby={hint ? id + 'h' : undefined} onchange={() => onchange?.(checked)} />
  <label for={id}>{label}<span class="state" aria-hidden="true">{checked ? 'On' : 'Off'}</span></label>
  {#if hint}<span class="hint" id="{id}h">{hint}</span>{/if}
</div>

<style>
  .toggle {
    display: grid;
    grid-template-columns: auto 1fr;
    column-gap: 0.75rem;
    align-items: center;
  }
  input[type='checkbox'] {
    appearance: none;
    width: 2.75rem;
    height: 1.5rem;
    border-radius: 99px;
    background: var(--surface);
    border: 1px solid var(--line2);
    position: relative;
    cursor: pointer;
    transition: background-color 0.12s;
  }
  input::after {
    content: '';
    position: absolute;
    top: 50%;
    left: 3px;
    width: 1rem;
    height: 1rem;
    border-radius: 50%;
    background: var(--line2);
    transform: translateY(-50%);
    transition: left 0.12s;
  }
  input:checked {
    background: var(--accent);
    border-color: var(--accent);
  }
  input:checked::after {
    left: calc(100% - 3px - 1rem);
    background: var(--on-accent);
  }
  input:disabled {
    opacity: 0.5;
    cursor: not-allowed;
  }
  input:focus-visible {
    border-radius: 99px;
  }
  label {
    font-weight: 600;
    cursor: pointer;
    padding: 0.2rem 0;
  }
  .state {
    margin-left: 0.5rem;
    font-weight: 400;
    font-size: 0.875rem;
    color: var(--ink2);
  }
  .hint {
    grid-column: 2;
  }
</style>
