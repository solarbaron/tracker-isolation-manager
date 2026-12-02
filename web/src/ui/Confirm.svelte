<script lang="ts">
  import { asker } from '../lib/store.svelte';
  import Btn from './Btn.svelte';
  import Modal from './Modal.svelte';
  import Text from './Text.svelte';

  const a = $derived(asker.current);
  let typed = $state('');
  $effect(() => {
    if (a) typed = '';
  });
</script>

{#if a}
  {#key a}
    <Modal title={a.title} onclose={() => asker.answer(false)}>
      {#each a.text as t (t)}<p>{t}</p>{/each}
      {#if a.type}<Text label="Type “{a.type}” to continue" bind:value={typed} mono />{/if}
      {#snippet actions()}
        <Btn onclick={() => asker.answer(false)}>{a.no ?? 'Cancel'}</Btn>
        <Btn kind={a.danger ? 'danger' : 'primary'} disabled={!!a.type && typed.trim() !== a.type} onclick={() => asker.answer(true)}>{a.yes}</Btn>
      {/snippet}
    </Modal>
  {/key}
{/if}
