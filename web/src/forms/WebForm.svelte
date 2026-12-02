<script lang="ts" module>
  import type { WebExit } from '../lib/types';
  import { proxyUrl, readProxy, type ProxyParts } from '../lib/proxy';

  export interface WebDraft {
    kind: WebExit['kind'];
    via_vpn: boolean;
    parts: ProxyParts;
    /** The server already has a proxy for this silo. */
    has: boolean;
  }

  export const newWeb = (w?: WebExit, has = false): WebDraft => ({
    kind: w?.kind ?? 'vpn',
    via_vpn: w?.via_vpn ?? true,
    parts: { scheme: 'socks5', host: '', port: '', user: '', password: '' },
    has,
  });

  const touched = (p: ProxyParts) => !!(p.host || p.port || p.user || p.password);

  export function webProblem(d: WebDraft): string {
    if (d.kind !== 'proxy') return '';
    if (d.has && !touched(d.parts)) return '';
    if (!readProxy(`${d.parts.host.trim()}:${d.parts.port.trim()}`)) return 'Fill in the proxy’s address and port.';
    return '';
  }

  export function buildWeb(d: WebDraft): WebExit {
    if (d.kind !== 'proxy') return { kind: d.kind, proxy_url: '', via_vpn: false };
    return { kind: 'proxy', proxy_url: touched(d.parts) ? proxyUrl(d.parts) : '', via_vpn: d.via_vpn };
  }
</script>

<script lang="ts">
  import { fromDateInput, toDateInput } from '../lib/format';
  import type { Rules } from '../lib/types';
  import Choice from '../ui/Choice.svelte';
  import Notice from '../ui/Notice.svelte';
  import Pick from '../ui/Pick.svelte';
  import Text from '../ui/Text.svelte';
  import Toggle from '../ui/Toggle.svelte';

  interface Props {
    d: WebDraft;
    rules: Rules;
    /** Name of the other silo that already uses the home address. */
    homeTaken?: string;
    slug: string;
    error?: string;
  }
  let { d = $bindable(), rules = $bindable(), homeTaken = '', slug, error = '' }: Props = $props();

  function paste(e: ClipboardEvent) {
    const p = readProxy(e.clipboardData?.getData('text') ?? '');
    if (p && (p.user || p.port)) {
      e.preventDefault();
      d.parts = p;
    }
  }
</script>

<div class="stack loose">
  <Choice
    legend="How should the website be reached?"
    hint="This is for the website and searches. Torrents always use the VPN."
    bind:value={d.kind}
    options={[
      { value: 'vpn', label: 'Same VPN', hint: 'Simple. Use this if the tracker allows VPNs on its website.' },
      { value: 'proxy', label: 'Fixed proxy', hint: 'A rented address that looks like a home. For trackers that forbid VPNs.' },
      { value: 'home', label: 'Home address', hint: homeTaken ? `Already used by ${homeTaken}. Only one silo may use it.` : 'The tracker sees your real address. Only one silo may use it. Needs a setting on the server: TIM_HOME_SILO.', disabled: !!homeTaken },
    ]}
  />

  {#if rules.web_vpn_allowed === 'no' && d.kind === 'vpn'}
    <Notice tone="bad" title="This does not match the tracker’s rules">You said this tracker forbids VPNs on its website. Pick another way.</Notice>
  {/if}

  {#if d.kind === 'proxy'}
    <Notice tone="warn" title="Buy the right kind of proxy">
      <p>It must be a <b>static</b> address (it never changes) and <b>dedicated</b> (only yours). Use a different one for every silo. Never use a “rotating” proxy: a changing address looks like a stolen account.</p>
      <p>Some trackers may still notice and ban you for it.</p>
    </Notice>
    {#if d.has}<p class="soft">A proxy is saved. Leave these boxes empty to keep it.</p>{/if}
    <div class="two">
      <Pick label="Kind of proxy" bind:value={d.parts.scheme} options={[['socks5', 'SOCKS5 (best)'], ['http', 'HTTP']]} />
      <Text label="Proxy address" mono bind:value={d.parts.host} onpaste={paste} hint="You can paste the whole line from the seller here." placeholder="proxy.example" error={error} />
      <Text label="Port" mono inputmode="numeric" bind:value={d.parts.port} placeholder="1080" />
      <Text label="User name" mono bind:value={d.parts.user} />
      <Text label="Password" secret mono bind:value={d.parts.password} />
      <Text label="Rental ends on" type="date" bind:value={() => toDateInput(rules.proxy_expires), (v) => (rules.proxy_expires = fromDateInput(String(v ?? '')))} hint="You get a reminder two weeks before." />
    </div>
    <Toggle label="Reach the proxy through the VPN" bind:checked={d.via_vpn} hint="Then the proxy company never sees your home address. Best choice." />
  {/if}

  {#if d.kind === 'home'}
    <Notice tone="warn" title="The tracker will see your home address"><p>Only choose this if the tracker already knows it and forbids anything else.</p><p>Torrents still use the VPN.</p><p>The server must allow it first: give TIM the setting <code class="break">TIM_HOME_SILO={slug || 'short-name'}</code> on the server and restart TIM.</p></Notice>
  {/if}
</div>
