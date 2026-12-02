<script lang="ts">
  import { tick, untrack } from 'svelte';
  import { api, message } from '../lib/api';
  import { domainOverlap, slugify, validSlug } from '../lib/format';
  import { link } from '../lib/router.svelte';
  import { store } from '../lib/store.svelte';
  import { buildVpn, choosePreset, describeVpn, vpnProblems } from '../lib/vpn';
  import { wizard } from '../lib/wizard.svelte';
  import { LANGS } from '../lib/places';
  import PlaceForm from '../forms/PlaceForm.svelte';
  import RulesForm from '../forms/RulesForm.svelte';
  import VpnForm from '../forms/VpnForm.svelte';
  import WebForm, { buildWeb, webProblem } from '../forms/WebForm.svelte';
  import Btn from '../ui/Btn.svelte';
  import Domains from '../ui/Domains.svelte';
  import Icon from '../ui/Icon.svelte';
  import Notice from '../ui/Notice.svelte';
  import Text from '../ui/Text.svelte';
  import WizardRun from './WizardRun.svelte';

  const STEPS = ['Tracker', 'Rules', 'Torrents', 'Website', 'Storage', 'Review'];
  const HEAD = [
    'Which tracker is this for?',
    'What are the tracker’s rules?',
    'How do torrents reach the internet?',
    'How is the website reached?',
    'Where do files go?',
    'Is everything right?',
  ];

  const d = $derived(wizard.d);
  let bad = $state<Record<string, string>>({});
  let error = $state('');
  let names = $state<Domains>();
  let head = $state<HTMLElement>();

  const others = $derived(store.overview?.silos ?? []);
  const homeTaken = $derived(others.find((x) => x.silo.web.kind === 'home')?.silo.name ?? '');
  const roots = $derived(store.overview?.storage ?? {});

  untrack(() => {
    if (!wizard.d.vpn.env.WIREGUARD_ADDRESSES) choosePreset(wizard.d.vpn, wizard.d.vpn.preset);
  });
  // One place to store files: pick it already.
  $effect(() => {
    const n = Object.keys(roots);
    if (n.length === 1 && !untrack(() => d.storage.length)) d.storage = n;
  });

  function problems(step: number): Record<string, string> {
    const out: Record<string, string> = {};
    if (step === 0) {
      if (!d.name.trim()) out.name = 'Give the silo a name.';
      else if (!validSlug(d.slug)) out.slug = 'Use 2 to 30 small letters, numbers or dashes. Start with a letter.';
      else if (others.some((o) => o.silo.slug === d.slug)) out.slug = 'Another silo already has this short name.';
      if (!d.domains.length) out.domains = 'Add at least one website name.';
      for (const o of others) {
        const x = domainOverlap(d.domains, o.silo.domains);
        if (x) out.domains = `${x} already belongs to ${o.silo.name}. Two silos can’t share a tracker.`;
      }
    }
    if (step === 2) Object.assign(out, vpnProblems(d.vpn));
    if (step === 3) {
      const w = webProblem(d.web);
      if (w) out.web = w;
    }
    if (step === 4 && !d.storage.length) out.storage = 'Pick at least one place.';
    return out;
  }

  async function to(step: number) {
    d.step = step;
    bad = {};
    error = '';
    await tick();
    window.scrollTo(0, 0);
    head?.focus({ preventScroll: true });
  }

  function next() {
    const ok = d.step !== 0 || (names?.commit() ?? true);
    bad = problems(d.step);
    if (!ok || Object.keys(bad).length) {
      tick().then(() => document.querySelector<HTMLElement>('[aria-invalid="true"]')?.focus());
      return;
    }
    return to(d.step + 1);
  }

  async function create() {
    for (let i = 0; i < 5; i++) {
      const p = problems(i);
      if (Object.keys(p).length) {
        await to(i);
        bad = p;
        return;
      }
    }
    error = '';
    const s = $state.snapshot(d);
    try {
      const entry = await api.createSilo({
        slug: s.slug, name: s.name.trim(), domains: s.domains, vpn: buildVpn(s.vpn), web: buildWeb(s.web),
        timezone: s.timezone.trim(), lang: s.lang, storage: s.storage, rules: s.rules, indexers: [],
      });
      store.put(entry);
      const made = entry.silo.slug || s.slug;
      // The keys are on the server now. Forget them here.
      wizard.reset();
      wizard.d.made = made;
      store.putState(await api.act(made, 'start'));
    } catch (x) {
      error = message(x);
    }
  }

  const WEB = { vpn: 'Same VPN as the torrents', proxy: 'Fixed proxy', home: 'Home address' };
  const YNU = { yes: 'yes', no: 'no', unknown: 'not known' };
</script>

<svelte:window onbeforeunload={(ev) => { if (!d.made && (d.name || d.vpn.env.WIREGUARD_PRIVATE_KEY)) ev.preventDefault(); }} />

{#if d.made}
  <WizardRun slug={d.made} startError={error} />
{:else}
  <div class="stack loose wiz">
    <div class="stack">
      <p class="soft">New silo</p>
      <ol class="steps">
        {#each STEPS as s, i (s)}
          <li class:done={i < d.step} aria-current={i === d.step ? 'step' : undefined}>
            <button type="button" disabled={i >= d.step} onclick={() => to(i)}>
              <span class="n">{#if i < d.step}<Icon name="check" size={14} />{:else}{i + 1}{/if}</span><span class="t">{s}</span>{#if i < d.step}<span class="offscreen">(done)</span>{/if}
            </button>
          </li>
        {/each}
      </ol>
      <h1 tabindex="-1" bind:this={head}><span class="offscreen">Step {d.step + 1} of {STEPS.length}: </span>{HEAD[d.step]}</h1>
    </div>

    <section class="card stack loose">
      {#if d.step === 0}
        <div class="two">
          <Text label="Name" bind:value={d.name} error={bad.name} maxlength={60} placeholder="Tracker A" oninput={() => { if (!d.ownSlug) d.slug = slugify(d.name); }} />
          <Text label="Short name" mono bind:value={d.slug} error={bad.slug} maxlength={30} hint="Used for its folder. Can’t be changed later." oninput={() => (d.ownSlug = !!d.slug)} />
        </div>
        <Domains bind:this={names} bind:value={d.domains} error={bad.domains} />
        <Notice tone="info">One silo is for one account. Second accounts on the same tracker are nearly always forbidden.</Notice>
      {:else if d.step === 1}
        <p class="soft">Read the rules page of the tracker and fill in what it says. “Don’t know yet” is fine: TIM will remind you.</p>
        <RulesForm bind:rules={d.rules} />
      {:else if d.step === 2}
        <VpnForm bind:d={d.vpn} {bad} />
      {:else if d.step === 3}
        <WebForm bind:d={d.web} bind:rules={d.rules} {homeTaken} slug={d.slug} error={bad.web} />
      {:else if d.step === 4}
        <PlaceForm bind:storage={d.storage} bind:timezone={d.timezone} bind:lang={d.lang} {roots} {bad} />
      {:else}
        <dl class="facts">
          <dt>Tracker</dt>
          <dd><b>{d.name}</b> <span class="soft mono">{d.slug}</span></dd>
          <dt>Website names</dt>
          <dd class="mono">{d.domains.join(', ')}</dd>
          <dt>VPN rules</dt>
          <dd>Torrents: {YNU[d.rules.vpn_allowed]}. Website: {YNU[d.rules.web_vpn_allowed]}.</dd>
          <dt>Torrents</dt>
          <dd>{describeVpn(d.vpn)}</dd>
          <dt>Website</dt>
          <dd>{WEB[d.web.kind]}{d.web.kind === 'proxy' ? `, ${d.web.parts.host}:${d.web.parts.port}${d.web.via_vpn ? ', through the VPN' : ''}` : ''}</dd>
          <dt>Files</dt>
          <dd>{d.storage.join(', ')}</dd>
          <dt>Browser</dt>
          <dd>{d.timezone || 'UTC'}, {LANGS.find(([v]) => v === d.lang)?.[1] ?? d.lang}</dd>
        </dl>
        {#if d.rules.web_vpn_allowed === 'no' && d.web.kind === 'vpn'}<Notice tone="bad" title="This does not match the tracker’s rules">The website would be reached through a VPN, which this tracker forbids.</Notice>{/if}
        <Notice tone="warn" title="Do you already have this account?">The tracker will see a new address. That can look like a stolen account. Tell its staff before your first login.</Notice>
        <p>TIM now makes the silo, starts its VPN and runs the safety checks. Torrents only start after all checks pass.</p>
      {/if}
    </section>

    {#if error}<Notice tone="bad" live>{error}</Notice>{/if}
    {#if Object.keys(bad).length}<p class="err" role="alert">Fix the red text first.</p>{/if}
    <div class="row between">
      <div class="row">
        {#if d.step > 0}<Btn icon="back" onclick={() => to(d.step - 1)}>Back</Btn>{/if}
        {#if d.step < 5}<Btn kind="primary" onclick={next}>Next</Btn>
        {:else}<Btn kind="primary" icon="check" onclick={create}>Create and start</Btn>{/if}
      </div>
      <div class="row">
        {#if d.name || d.step}<Btn kind="quiet" onclick={() => { wizard.reset(); bad = {}; error = ''; choosePreset(wizard.d.vpn, 'proton'); }}>Start over</Btn>{/if}
        <a class="btn quiet" href={link()}>Leave</a>
      </div>
    </div>
  </div>
{/if}

<style>
  .wiz {
    max-width: 54rem;
  }
  .steps {
    display: flex;
    gap: 0.25rem;
  }
  .steps li {
    flex: 1;
    min-width: 0;
    border-top: 4px solid var(--line);
  }
  .steps li.done {
    border-color: var(--accent);
  }
  .steps li[aria-current] {
    border-color: var(--accent);
  }
  .steps button {
    display: flex;
    align-items: center;
    gap: 0.4rem;
    width: 100%;
    padding: 0.5rem 0;
    border: 0;
    background: none;
    font: inherit;
    font-size: 0.9375rem;
    color: var(--ink2);
    text-align: left;
    cursor: pointer;
  }
  .steps button:disabled {
    cursor: default;
  }
  .steps li[aria-current] button {
    color: var(--accent);
    font-weight: 700;
  }
  .steps li.done button:hover {
    text-decoration: underline;
  }
  .n {
    font-variant-numeric: tabular-nums;
  }
  @media (max-width: 640px) {
    .steps .t {
      display: none;
    }
    .steps li[aria-current] {
      flex: 3;
    }
    .steps li[aria-current] .t {
      display: inline;
    }
  }
</style>
