<script lang="ts">
  import Icon from './Icon.svelte';

  interface Props {
    label: string;
    value: string | number | null;
    hint?: string;
    error?: string;
    type?: 'text' | 'number' | 'date' | 'url' | 'password';
    placeholder?: string;
    mono?: boolean;
    /** Never shown back by the server. */
    secret?: boolean;
    saved?: boolean;
    area?: boolean;
    list?: string[];
    autocomplete?: AutoFill;
    inputmode?: 'numeric' | 'decimal' | 'text' | 'url';
    min?: number;
    max?: number;
    step?: number | 'any';
    maxlength?: number;
    disabled?: boolean;
    oninput?: () => void;
    onpaste?: (e: ClipboardEvent) => void;
  }
  let {
    label, value = $bindable(), hint = '', error = '', type = 'text', placeholder = '', mono = false, secret = false, saved = false,
    area = false, list, autocomplete = 'off', inputmode, min, max, step, maxlength, disabled = false, oninput, onpaste,
  }: Props = $props();

  const id = $props.id();
  let shown = $state(false);
  const about = $derived([hint || saved ? id + 'h' : '', error ? id + 'e' : ''].filter(Boolean).join(' ') || undefined);
  const ph = $derived(placeholder || (saved ? '•••••••• (saved)' : ''));
</script>

<div class="field">
  <label for={id}>{label}</label>
  {#if area}
    <textarea {id} class:mono bind:value placeholder={ph} {disabled} {maxlength} aria-invalid={!!error} aria-describedby={about} {oninput} {onpaste} spellcheck={mono ? 'false' : undefined}></textarea>
  {:else if secret}
    <div class="secret">
      <input {id} class:mono type={shown ? 'text' : 'password'} bind:value placeholder={ph} {disabled} {maxlength} {autocomplete} aria-invalid={!!error} aria-describedby={about} {oninput} {onpaste} spellcheck="false" autocapitalize="off" data-1p-ignore={autocomplete === 'off' ? '' : undefined} data-lpignore={autocomplete === 'off' ? 'true' : undefined} />
      <button type="button" class="eye" aria-label="Show what I typed in “{label}”" aria-pressed={shown} disabled={!value} onclick={() => (shown = !shown)}>
        <Icon name={shown ? 'eyeoff' : 'eye'} />
      </button>
    </div>
  {:else if type === 'number'}
    <input {id} type="number" bind:value placeholder={ph} {disabled} {inputmode} {min} {max} {step} aria-invalid={!!error} aria-describedby={about} {oninput} />
  {:else}
    <input {id} class:mono {type} bind:value placeholder={ph} {disabled} {inputmode} {maxlength} {autocomplete} list={list ? id + 'l' : undefined} aria-invalid={!!error} aria-describedby={about} {oninput} {onpaste} spellcheck={mono ? 'false' : undefined} autocapitalize={mono ? 'off' : undefined} />
    {#if list}<datalist id="{id}l">{#each list as o (o)}<option value={o}></option>{/each}</datalist>{/if}
  {/if}
  {#if hint || saved}
    <span class="hint" id="{id}h">{#if saved}Saved. Leave empty to keep it. {/if}{hint}</span>
  {/if}
  {#if error}<span class="err" id="{id}e">{error}</span>{/if}
</div>

<style>
  .secret {
    position: relative;
  }
  .secret input {
    padding-right: 3rem;
  }
  .eye {
    position: absolute;
    inset: 0 0 0 auto;
    width: 2.75rem;
    display: grid;
    place-items: center;
    border: 0;
    background: none;
    color: var(--ink2);
    cursor: pointer;
  }
  .eye:disabled {
    opacity: 0.4;
    cursor: default;
  }
</style>
