<script lang="ts">
  import { parseWgConf } from '../lib/wgconf';
  import { applyConf, canAutoPort, choosePreset, OTHER_PROVIDERS, PLACE_LABEL, presetOf, PRESETS, usesExact, type PresetId, type VpnDraft } from '../lib/vpn';
  import Choice from '../ui/Choice.svelte';
  import Icon from '../ui/Icon.svelte';
  import Notice from '../ui/Notice.svelte';
  import Pick from '../ui/Pick.svelte';
  import Text from '../ui/Text.svelte';
  import Toggle from '../ui/Toggle.svelte';

  let { d = $bindable(), bad = {} }: { d: VpnDraft; bad?: Record<string, string> } = $props();

  const preset = $derived(presetOf(d));
  const exact = $derived(usesExact(d));
  const id = $props.id();

  let conf = $state('');
  let confError = $state('');
  let confOk = $state(false);
  let notes = $state<string[]>([]);

  function read(text: string) {
    const r = parseWgConf(text);
    confOk = r.ok;
    confError = r.ok ? '' : r.error;
    notes = r.ok ? r.conf.notes : [];
    if (r.ok) {
      applyConf(d, r.conf);
      // Don't leave the private key standing in the big box.
      conf = '';
    }
  }

  async function file(e: Event) {
    const input = e.currentTarget as HTMLInputElement;
    const f = input.files?.[0];
    if (f) read(await f.text());
    input.value = '';
  }
</script>

<div class="stack loose">
  <Choice
    legend="VPN company"
    hint="A VPN hides your home address. The tracker will see the VPN’s address instead."
    value={d.preset}
    options={PRESETS.map((p) => ({ value: p.id, label: p.label, hint: p.blurb }))}
    onchange={(v) => choosePreset(d, v as PresetId)}
  />

  {#if preset.types.length > 1}
    <Choice
      legend="Kind of connection"
      compact
      bind:value={d.type}
      options={[{ value: 'wireguard', label: 'WireGuard', hint: 'Faster. Best choice' }, { value: 'openvpn', label: 'OpenVPN', hint: 'Older' }]}
    />
  {/if}

  {#if d.preset === 'other'}
    <Pick label="Which company?" bind:value={d.otherProvider} options={[['', 'Pick one…'], ...OTHER_PROVIDERS.map((p): [string, string] => [p, p])]} error={bad.otherProvider} />
  {/if}

  {#if d.type === 'wireguard'}
    <div class="paste stack tight">
      <div class="field">
        <label for="{id}c">Paste your WireGuard file</label>
        <textarea
          id="{id}c"
          class="mono"
          bind:value={conf}
          rows="4"
          spellcheck="false"
          autocapitalize="off"
          placeholder={'[Interface]\nPrivateKey = …'}
          aria-describedby="{id}ch"
          oninput={() => { if (conf.trim().length > 60) read(conf); else confError = ''; }}
        ></textarea>
        <span class="hint" id="{id}ch">Download it from your VPN company’s website. It is read here in the page, and fills in the boxes below.</span>
      </div>
      <div class="row">
        <label class="btn small" for="{id}f"><Icon name="file" size={16} />Choose a .conf file</label>
        <input id="{id}f" class="offscreen" type="file" accept=".conf,text/plain" onchange={file} />
      </div>
      {#if confError}<Notice tone="bad" live>{confError}</Notice>{/if}
      {#if confOk}<Notice tone="ok" live>The file was read. Check the boxes below.</Notice>{/if}
      {#each notes as n (n)}<Notice tone="warn">{n}</Notice>{/each}
    </div>

    <div class="two">
      <Text label="Private key" secret mono bind:value={d.env.WIREGUARD_PRIVATE_KEY} saved={d.has.WIREGUARD_PRIVATE_KEY} error={bad.WIREGUARD_PRIVATE_KEY} />
      <Text label="Address inside the VPN" mono bind:value={d.env.WIREGUARD_ADDRESSES} placeholder="10.2.0.2/32" error={bad.WIREGUARD_ADDRESSES} />
      {#if exact || d.env.WIREGUARD_PRESHARED_KEY || d.has.WIREGUARD_PRESHARED_KEY || d.preset === 'airvpn'}
        <Text label="Preshared key" secret mono bind:value={d.env.WIREGUARD_PRESHARED_KEY} saved={d.has.WIREGUARD_PRESHARED_KEY} hint="Only if your file has one." error={bad.WIREGUARD_PRESHARED_KEY} />
      {/if}
    </div>

    {#if d.preset !== 'custom'}
      <Toggle label="Always use the one server from the file" bind:checked={d.exact} hint="Best choice. The tracker then keeps seeing the same address." />
    {/if}

    {#if exact}
      <div class="two">
        <Text label="Server address" mono bind:value={d.env.WIREGUARD_ENDPOINT_IP} placeholder="203.0.113.5" error={bad.WIREGUARD_ENDPOINT_IP} />
        <Text label="Server port" mono inputmode="numeric" bind:value={d.env.WIREGUARD_ENDPOINT_PORT} placeholder="51820" error={bad.WIREGUARD_ENDPOINT_PORT} />
        <Text label="Server’s public key" secret mono bind:value={d.env.WIREGUARD_PUBLIC_KEY} saved={d.has.WIREGUARD_PUBLIC_KEY} error={bad.WIREGUARD_PUBLIC_KEY} />
      </div>
    {/if}
  {:else}
    <div class="two">
      <Text label="VPN user name" secret bind:value={d.env.OPENVPN_USER} saved={d.has.OPENVPN_USER} error={bad.OPENVPN_USER} hint={d.preset === 'proton' ? 'The OpenVPN name from your Proton account page. Add +pmp at the end to get an open port.' : ''} />
      <Text label="VPN password" secret bind:value={d.env.OPENVPN_PASSWORD} saved={d.has.OPENVPN_PASSWORD} error={bad.OPENVPN_PASSWORD} />
    </div>
  {/if}

  {#if !exact && preset.places.length}
    <fieldset>
      <legend>Which server?</legend>
      <p class="hint gap">Every silo needs a different server.</p>
      <div class="two">
        {#each preset.places as k (k)}
          <Text label={PLACE_LABEL[k][0]} hint={PLACE_LABEL[k][1]} bind:value={d.env[k]} />
        {/each}
      </div>
    </fieldset>
  {/if}

  <fieldset>
    <legend>Open port</legend>
    <p class="hint gap">An open port lets other people connect to you. That helps your upload.</p>
    {#if canAutoPort(d)}
      <Toggle label="Ask {preset.id === 'other' ? d.otherProvider : preset.label} for an open port" bind:checked={d.autoPort} hint="The port is set up for you. It may change now and then." />
    {:else if preset.port === 'manual'}
      <div class="two">
        <Text label="Port number" mono inputmode="numeric" bind:value={d.env.FIREWALL_VPN_INPUT_PORTS} hint="Pick a port on your VPN company’s website and type it here. Leave empty if you have none. Use a different one for every silo." error={bad.FIREWALL_VPN_INPUT_PORTS} />
      </div>
    {:else}
      <p>{preset.label} has no open ports. Torrents still work, but fewer people can connect to you.</p>
    {/if}
  </fieldset>
</div>

<style>
  .gap {
    margin-bottom: 0.5rem;
  }
  .paste {
    background: var(--sunk);
    border: 1px dashed var(--line2);
    border-radius: var(--r2);
    padding: 1rem;
  }
  input[type='file']:focus-visible {
    outline: none;
  }
  .row:has(input:focus-visible) label {
    outline: 3px solid var(--accent);
    outline-offset: 2px;
  }
</style>
