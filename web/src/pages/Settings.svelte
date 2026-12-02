<script lang="ts">
  import { api, message } from '../lib/api';
  import { said, store } from '../lib/store.svelte';
  import type { Settings } from '../lib/types';
  import Btn from '../ui/Btn.svelte';
  import Loading from '../ui/Loading.svelte';
  import Notice from '../ui/Notice.svelte';
  import Text from '../ui/Text.svelte';
  import TwoFactor from './TwoFactor.svelte';

  let s = $state<Settings | null>(null);
  let error = $state('');
  api.settings().then((x) => (s = x), (x) => (error = message(x)));

  const roots = $derived([...new Set([...Object.keys(store.overview?.storage ?? {}), ...Object.keys(s?.min_free_gb ?? {})])].sort());
  const bad = $derived(
    !s ? '' : !(s.check_minutes >= 1 && s.check_minutes <= 60) ? 'Check every 1 to 60 minutes.' : !(s.browser_idle_minutes >= 0 && s.browser_idle_minutes <= 1440) ? 'Close browsers after 0 to 1440 minutes.' : '',
  );
  async function save() {
    if (!s) return;
    await api.saveSettings($state.snapshot(s));
    said('Settings saved');
  }

  let old = $state('');
  let one = $state('');
  let two = $state('');
  let passError = $state('');
  async function password() {
    passError = one.length < 12 ? 'Use at least 12 characters.' : one !== two ? 'The two new passwords are not the same.' : '';
    if (passError) return;
    try {
      await api.password(old, one);
      old = one = two = '';
      said('Password changed. Other devices were logged out.');
    } catch (x) {
      passError = message(x);
    }
  }
  async function logout() {
    await api.logout();
    store.loggedOut();
    location.hash = '';
  }
</script>

<div class="stack loose page">
  <div class="row between">
    <h1 tabindex="-1">Settings</h1>
    <Btn icon="logout" onclick={logout}>Log out</Btn>
  </div>

  <section class="card stack">
    <h2>Safety</h2>
    {#if error}<Notice tone="bad">{error}</Notice>
    {:else if !s}<Loading />
    {:else}
      <div class="two">
        <Text label="Check every (minutes)" type="number" inputmode="numeric" min={1} max={60} bind:value={s.check_minutes} hint="How often all safety checks run again." />
        <Text label="Close unused browsers after (minutes)" type="number" inputmode="numeric" min={0} bind:value={s.browser_idle_minutes} hint="Saves memory. 0 = never." />
      </div>
      {#if roots.length}
        <fieldset>
          <legend>Keep this much space free (GB)</legend>
          <p class="hint gap">Below this, downloads pause. Seeding goes on. 1000 GB = 1 TB.</p>
          <div class="two">
            {#each roots as n (n)}
              <Text label={n} type="number" inputmode="numeric" min={0} bind:value={() => s!.min_free_gb[n] ?? 0, (v) => (s!.min_free_gb[n] = Math.max(0, Math.round(Number(v) || 0)))} hint={store.overview?.storage[n] ?? ''} />
            {/each}
          </div>
        </fieldset>
      {/if}
      {#if bad}<p class="err" role="alert">{bad}</p>{/if}
      <div><Btn kind="primary" disabled={!!bad} onclick={save}>Save</Btn></div>
    {/if}
  </section>

  <section class="card stack">
    <h2>Password</h2>
    <form class="stack" onsubmit={(e) => { e.preventDefault(); password(); }}>
      <div class="two">
        <Text label="Current password" secret bind:value={old} autocomplete="current-password" />
        <Text label="New password" secret bind:value={one} autocomplete="new-password" hint="At least 12 characters." />
        <Text label="New password again" secret bind:value={two} autocomplete="new-password" />
      </div>
      {#if passError}<Notice tone="bad" live>{passError}</Notice>{/if}
      <div><Btn type="submit" kind="primary" disabled={!old || !one || !two}>Change password</Btn></div>
    </form>
  </section>

  <TwoFactor />

  <p class="soft small">TIM {store.overview?.version ?? ''}</p>
</div>

<style>
  .page {
    max-width: 54rem;
  }
  .gap {
    margin-bottom: 0.5rem;
  }
</style>
