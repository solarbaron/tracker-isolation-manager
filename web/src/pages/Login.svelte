<script lang="ts">
  import { tick } from 'svelte';
  import { api, ApiError, message } from '../lib/api';
  import { store } from '../lib/store.svelte';
  import Btn from '../ui/Btn.svelte';
  import Notice from '../ui/Notice.svelte';
  import Text from '../ui/Text.svelte';
  import Gate from './Gate.svelte';

  let password = $state('');
  let code = $state('');
  let step = $state<'password' | 'code'>('password');
  let error = $state('');
  let busy = $state(false);
  let form: HTMLFormElement;

  const focus = () => tick().then(() => form?.querySelector('input')?.focus());
  $effect(() => {
    focus();
  });

  async function submit(e: SubmitEvent) {
    e.preventDefault();
    if (!password || (step === 'code' && !code.trim())) return;
    busy = true;
    error = '';
    try {
      await api.login(password, step === 'code' ? code.replace(/\s/g, '') : '');
      password = '';
      await store.loadSession();
    } catch (x) {
      if (x instanceof ApiError && x.body.need_code && step === 'password') {
        step = 'code';
        focus();
      } else {
        error = message(x);
        code = '';
      }
    }
    busy = false;
  }
</script>

<Gate title={step === 'code' ? 'One more step' : 'Log in'}>
  <form class="stack" bind:this={form} onsubmit={submit}>
    {#if step === 'password'}
      <Text label="Password" secret bind:value={password} autocomplete="current-password" />
    {:else}
      <p>Open your authenticator app and type the 6 numbers it shows for TIM.</p>
      <Text label="Code" bind:value={code} inputmode="numeric" autocomplete="one-time-code" mono maxlength={9} />
    {/if}
    {#if error}<Notice tone="bad" live>{error}</Notice>{/if}
    <Btn type="submit" kind="primary" {busy} disabled={step === 'password' ? !password : !code.trim()}>Log in</Btn>
    {#if step === 'code'}
      <Btn kind="quiet" onclick={() => { step = 'password'; code = ''; error = ''; focus(); }}>Back to password</Btn>
    {/if}
  </form>
</Gate>
