<script lang="ts">
  import { api, message } from '../lib/api';
  import { store } from '../lib/store.svelte';
  import Btn from '../ui/Btn.svelte';
  import Notice from '../ui/Notice.svelte';
  import Text from '../ui/Text.svelte';
  import Gate from './Gate.svelte';

  let one = $state('');
  let two = $state('');
  let error = $state('');
  let busy = $state(false);

  async function submit(e: SubmitEvent) {
    e.preventDefault();
    error = one.length < 12 ? 'Use at least 12 characters.' : one !== two ? 'The two passwords are not the same.' : '';
    if (error) return;
    busy = true;
    try {
      await api.setup(one);
      await store.loadSession();
    } catch (x) {
      error = message(x);
    }
    busy = false;
  }
</script>

<Gate title="Welcome to TIM">
  <p>TIM keeps every tracker account in its own sealed box, called a <b>silo</b>. Choose a password to protect this page.</p>
  <form class="stack" onsubmit={submit}>
    <Text label="New password" secret bind:value={one} autocomplete="new-password" hint="At least 12 characters. A few random words work well." />
    <Text label="Same password again" secret bind:value={two} autocomplete="new-password" />
    {#if error}<Notice tone="bad" live>{error}</Notice>{/if}
    <Btn type="submit" kind="primary" {busy}>Set password</Btn>
  </form>
  <p class="soft small">Write it down somewhere safe. It can’t be recovered by email.</p>
</Gate>
