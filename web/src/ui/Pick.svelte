<script lang="ts">
  interface Props {
    label: string;
    value: string;
    options: [string, string][];
    hint?: string;
    error?: string;
    hideLabel?: boolean;
    disabled?: boolean;
    onchange?: () => void;
  }
  let { label, value = $bindable(), options, hint = '', error = '', hideLabel = false, disabled = false, onchange }: Props = $props();
  const id = $props.id();
</script>

<div class="field">
  <label for={id} class:offscreen={hideLabel}>{label}</label>
  <select {id} bind:value {disabled} {onchange} aria-invalid={!!error} aria-describedby={[hint ? id + 'h' : '', error ? id + 'e' : ''].filter(Boolean).join(' ') || undefined}>
    {#each options as [v, text] (v)}<option value={v}>{text}</option>{/each}
  </select>
  {#if hint}<span class="hint" id="{id}h">{hint}</span>{/if}
  {#if error}<span class="err" id="{id}e">{error}</span>{/if}
</div>
