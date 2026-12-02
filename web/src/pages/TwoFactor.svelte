<script lang="ts">
  import { api, message } from '../lib/api';
  import { qr, qrPath } from '../lib/qr';
  import { said, store } from '../lib/store.svelte';
  import Btn from '../ui/Btn.svelte';
  import CopyRow from '../ui/CopyRow.svelte';
  import Notice from '../ui/Notice.svelte';
  import Pill from '../ui/Pill.svelte';
  import Text from '../ui/Text.svelte';

  const on = $derived(!!store.session?.totp);
  let setup = $state.raw<{ secret: string; url: string } | null>(null);
  let leaving = $state(false);
  let code = $state('');
  let password = $state('');
  let error = $state('');

  const code6 = $derived(code.replace(/\s/g, ''));
  const picture = $derived.by(() => {
    if (!setup) return null;
    try {
      const m = qr(setup.url);
      return { size: m.length, path: qrPath(m) };
    } catch {
      return null;
    }
  });

  function clear() {
    setup = null;
    leaving = false;
    code = password = error = '';
  }
  async function attempt(f: () => Promise<unknown>, text: string) {
    error = '';
    try {
      await f();
      clear();
      said(text);
      await store.loadSession();
    } catch (x) {
      error = message(x);
      code = '';
    }
  }
</script>

<section class="card stack">
  <div class="row"><h2>Two-step login (2FA)</h2><Pill tone={on ? 'ok' : 'warn'} icon={on ? 'check' : 'alert'} text={on ? 'On' : 'Off'} /></div>
  <p>After your password, you also type 6 numbers from an app on your phone. A stolen password alone is then useless.</p>

  {#if setup}
    <ol class="stack">
      <li>
        <b>Scan this with an authenticator app</b>
        <div class="scan">
          {#if picture}
            <svg class="qr" viewBox="-4 -4 {picture.size + 8} {picture.size + 8}" role="img" aria-label="QR code for your authenticator app" shape-rendering="crispEdges"><rect x="-4" y="-4" width="100%" height="100%" fill="#fff" /><path d={picture.path} fill="#000" /></svg>
          {/if}
          <div class="grow">
            <p class="soft">Can’t scan? Type in the secret, or paste the address into the app.</p>
            <CopyRow label="Secret" value={setup.secret} />
            <CopyRow label="Address" value={setup.url} />
          </div>
        </div>
      </li>
      <li>
        <b>Type the 6 numbers the app shows</b>
        <form class="stack tight" onsubmit={(e) => { e.preventDefault(); if (code6.length === 6) attempt(() => api.totpConfirm(code6), 'Two-step login is on'); }}>
          <div class="code"><Text label="Code" mono inputmode="numeric" autocomplete="one-time-code" maxlength={9} bind:value={code} /></div>
          {#if error}<Notice tone="bad" live>{error}</Notice>{/if}
          <div class="row"><Btn type="submit" kind="primary" disabled={code6.length !== 6}>Turn on</Btn><Btn onclick={clear}>Cancel</Btn></div>
        </form>
      </li>
    </ol>
  {:else if leaving}
    <form class="stack" onsubmit={(e) => { e.preventDefault(); attempt(() => api.totpDisable(password, code6), 'Two-step login is off'); }}>
      <div class="two">
        <Text label="Password" secret autocomplete="current-password" bind:value={password} />
        <Text label="Code" mono inputmode="numeric" autocomplete="one-time-code" maxlength={9} bind:value={code} />
      </div>
      {#if error}<Notice tone="bad" live>{error}</Notice>{/if}
      <div class="row"><Btn type="submit" kind="danger" disabled={!password || code6.length !== 6}>Turn off two-step login</Btn><Btn onclick={clear}>Cancel</Btn></div>
    </form>
  {:else if on}
    <div><Btn onclick={() => { leaving = true; }}>Turn off…</Btn></div>
  {:else}
    <div><Btn kind="primary" icon="lock" onclick={async () => { setup = await api.totpStart(); }}>Set up two-step login</Btn></div>
  {/if}
</section>

<style>
  ol {
    list-style: decimal;
    padding-left: 1.25rem;
  }
  .scan {
    display: flex;
    flex-wrap: wrap;
    gap: 1.25rem;
    margin-top: 0.5rem;
    align-items: flex-start;
  }
  .scan .grow {
    flex-basis: 16rem;
  }
  .qr {
    width: 13rem;
    height: 13rem;
    border-radius: var(--r2);
    flex: none;
  }
  .code {
    max-width: 12rem;
    margin-top: 0.5rem;
  }
</style>
