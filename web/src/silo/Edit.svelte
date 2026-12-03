<script lang="ts">
  import { untrack } from 'svelte';
  import { api, message } from '../lib/api';
  import { buildVpn, readVpn, vpnProblems } from '../lib/vpn';
  import { domainOverlap } from '../lib/format';
  import { go } from '../lib/router.svelte';
  import { ask, said, store } from '../lib/store.svelte';
  import PlaceForm from '../forms/PlaceForm.svelte';
  import VpnForm from '../forms/VpnForm.svelte';
  import WebForm, { buildWeb, newWeb, webProblem } from '../forms/WebForm.svelte';
  import type { Entry } from '../lib/types';
  import Btn from '../ui/Btn.svelte';
  import Domains from '../ui/Domains.svelte';
  import Notice from '../ui/Notice.svelte';
  import Text from '../ui/Text.svelte';
  import SpeedCard from './SpeedCard.svelte';

  let { e }: { e: Entry } = $props();

  // Copied once: an update from the server must not wipe what is being typed.
  const fresh = () => ({
    name: e.silo.name,
    domains: [...e.silo.domains],
    vpn: readVpn(e.silo.vpn, e.silo.has_vpn),
    web: newWeb(e.silo.web, e.silo.has_proxy_url),
    rules: { ...e.silo.rules },
    storage: [...e.silo.storage],
    timezone: e.silo.timezone,
    lang: e.silo.lang || 'en_US.UTF-8',
  });
  let d = $state(untrack(fresh));
  let bad = $state<Record<string, string>>({});
  let error = $state('');
  let names = $state<Domains>();

  const others = $derived((store.overview?.silos ?? []).filter((x) => x.silo.slug !== e.silo.slug));
  const homeTaken = $derived(others.find((x) => x.silo.web.kind === 'home')?.silo.name ?? '');

  function problems(): Record<string, string> {
    const out: Record<string, string> = { ...vpnProblems(d.vpn) };
    if (!d.name.trim()) out.name = 'Give the silo a name.';
    if (!d.domains.length) out.domains = 'Add at least one website name.';
    for (const o of others) {
      const x = domainOverlap(d.domains, o.silo.domains);
      if (x) out.domains = `${x} already belongs to ${o.silo.name}.`;
    }
    const w = webProblem(d.web);
    if (w) out.web = w;
    if (!d.storage.length) out.storage = 'Pick at least one place.';
    return out;
  }

  async function save() {
    error = '';
    const ok = names?.commit() ?? true;
    bad = problems();
    if (!ok || Object.keys(bad).length) {
      error = 'Some boxes need your attention. Look for the red text.';
      return;
    }
    const s = $state.snapshot(d);
    const web = buildWeb(s.web);
    const moves = web.kind !== e.silo.web.kind || !!web.proxy_url;
    if (moves) {
      const yes = await ask({
        title: 'Change how the website is reached?',
        text: ['The tracker will see a new address. For an account you already have, that can look stolen. It can help to tell the tracker’s staff first.'],
        yes: 'Change it',
      });
      if (!yes) return;
    }
    try {
      store.put(await api.updateSilo(e.silo.slug, {
        name: s.name.trim(), domains: s.domains, vpn: buildVpn(s.vpn), web, rules: s.rules,
        storage: s.storage, timezone: s.timezone.trim(), lang: s.lang,
      }));
      d = fresh();
      said('Silo saved');
    } catch (x) {
      error = message(x);
    }
  }

  async function remove() {
    const yes = await ask({
      title: `Delete ${e.silo.name}?`,
      text: ['The silo’s VPN, browser and torrent client are removed, and TIM forgets its settings.', 'Downloaded files are not deleted. But nothing seeds them any more, so you may owe seed time.'],
      yes: 'Delete silo',
      danger: true,
      type: e.silo.slug,
    });
    if (!yes) return;
    await api.deleteSilo(e.silo.slug);
    said('Silo deleted');
    go();
    await store.refresh();
  }
</script>

<div class="stack loose">
  <SpeedCard {e} />
  <section class="card stack">
    <h2>Tracker</h2>
    <div class="two"><Text label="Name" bind:value={d.name} error={bad.name} maxlength={60} hint="Short name: {e.silo.slug}. It can’t be changed." /></div>
    <Domains bind:this={names} bind:value={d.domains} error={bad.domains} />
  </section>
  <section class="card stack"><h2>Torrents: way out</h2><VpnForm bind:d={d.vpn} {bad} /></section>
  <section class="card stack"><h2>Website: way out</h2><WebForm bind:d={d.web} bind:rules={d.rules} {homeTaken} slug={e.silo.slug} error={bad.web} /></section>
  <section class="card stack"><h2>Storage and language</h2><PlaceForm bind:storage={d.storage} bind:timezone={d.timezone} bind:lang={d.lang} roots={store.overview?.storage ?? {}} fixed={e.silo.storage} {bad} /></section>

  <div class="save stack tight">
    {#if error}<Notice tone="bad" live>{error}</Notice>{/if}
    <div class="row"><Btn kind="primary" onclick={save}>Save changes</Btn><Btn onclick={() => { d = fresh(); bad = {}; error = ''; }}>Undo changes</Btn></div>
    <p class="soft small">If the silo is on, the changed parts restart and all safety checks run again.</p>
  </div>

  <section class="card stack">
    <h2>Delete silo</h2>
    <p>Removes the silo, but never your files.</p>
    <div><Btn icon="trash" onclick={remove}>Delete silo…</Btn></div>
  </section>
</div>
