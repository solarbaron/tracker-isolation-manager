<script lang="ts">
  import { api } from '../lib/api';
  import { ago, bytes, dateTime, ratio, speed } from '../lib/format';
  import { link } from '../lib/router.svelte';
  import { limitWords } from '../lib/speed';
  import { ask, said, store } from '../lib/store.svelte';
  import { checkWords, PARTS, partSince, partWords, reminders, webExitWords } from '../lib/words';
  import type { Entry } from '../lib/types';
  import Btn from '../ui/Btn.svelte';
  import CheckList from '../ui/CheckList.svelte';
  import Icon from '../ui/Icon.svelte';
  import Notice from '../ui/Notice.svelte';
  import Pill from '../ui/Pill.svelte';
  import PlugTest from './PlugTest.svelte';

  let { e }: { e: Entry } = $props();
  const s = $derived(e.state);
  const slug = $derived(e.silo.slug);
  const todo = $derived(reminders(e));
  const moved = $derived(!!e.silo.pinned_web_ip && !!s.web_ip && s.web_ip !== e.silo.pinned_web_ip);
  const failed = $derived(s.checks.filter((c) => !c.ok));

  async function accept() {
    const yes = await ask({
      title: 'Accept the new website address?',
      text: [
        `Before: ${e.silo.pinned_web_ip}. Now: ${s.web_ip}.`,
        'The tracker will see you log in from a new address. That can look like a stolen account. Only accept if you know why it changed, for example because you rented a new proxy.',
      ],
      yes: 'Accept new address',
    });
    if (!yes) return;
    store.putState(await api.act(slug, 'accept-address'));
    await store.refresh();
    said('New address accepted');
  }
</script>

<div class="stack loose">
  {#if !moved && (s.phase === 'blocked' || s.phase === 'failed')}
    <Notice tone={s.phase === 'blocked' ? 'bad' : 'warn'} title={s.phase === 'blocked' ? 'The torrents were stopped to keep you safe' : 'Something does not work'}>
      {#if s.reason}<p>{s.reason}</p>{/if}
      {#if failed.length}<p>Failed: {failed.map((c) => checkWords(c.name)[0].toLowerCase()).join(', ')}.</p>{/if}
      <p>TIM keeps trying by itself.</p>
    </Notice>
  {/if}
  {#if moved}
    <Notice tone={s.phase === 'blocked' ? 'bad' : 'warn'} title="The website address has changed">
      <p>Before: <span class="mono">{e.silo.pinned_web_ip}</span>. Now: <span class="mono">{s.web_ip}</span>. Torrents stay off until you decide, because a sudden change can look like a stolen account.</p>
      {#if failed.some((c) => c.name !== 'pinned_ip')}<p>Also failed: {failed.filter((c) => c.name !== 'pinned_ip').map((c) => checkWords(c.name)[0].toLowerCase()).join(', ')}.</p>{/if}
      <Btn small onclick={accept}>Accept new address…</Btn>
    </Notice>
  {/if}

  {#if todo.length}
    <section class="card stack tight">
      <h2>Reminders</h2>
      <ul class="stack tight">
        {#each todo as r (r.text)}
          <li class="row t-{r.tone}"><span class="tone"><Icon name={r.tone === 'info' ? 'info' : 'alert'} /></span>{#if r.tab}<a class="grow" href={link('silo', slug, r.tab)}>{r.text}</a>{:else}<span class="grow">{r.text}</span>{/if}</li>
        {/each}
      </ul>
    </section>
  {/if}

  <div class="cols">
    <section class="card stack">
      <h2>Addresses and numbers</h2>
      <dl class="facts num">
        <dt>Website</dt>
        <dd><span class="mono">{s.web_ip || '–'}</span> <span class="soft">{webExitWords(e.silo)}</span></dd>
        <dt>Torrents</dt>
        <dd><span class="mono">{s.torrent_ip || '–'}</span> <span class="soft">VPN</span></dd>
        <dt>Open port</dt>
        <dd>{s.port || 'none'}</dd>
        <dt>Down</dt>
        <dd>{speed(s.down_speed)} {#if e.silo.limits.down_kib}<a href={link('silo', slug, 'settings')}>{limitWords(e.silo.limits.down_kib)}</a>{/if}</dd>
        <dt>Up</dt>
        <dd>{speed(s.up_speed)} {#if e.silo.limits.up_kib}<a href={link('silo', slug, 'settings')}>{limitWords(e.silo.limits.up_kib)}</a>{/if}</dd>
        <dt>Ratio</dt>
        <dd>{ratio(s.ratio)} <span class="soft">uploaded ÷ downloaded</span></dd>
        <dt>Torrents</dt>
        <dd>{s.torrents}</dd>
        {#each Object.entries(s.free_space) as [n, b] (n)}
          <dt>Free on {n}</dt>
          <dd>{bytes(b)}</dd>
        {/each}
      </dl>
    </section>

    <section class="card stack">
      <h2>Parts</h2>
      <ul class="parts">
        {#each PARTS as [key, name, help] (key)}
          {@const p = s.parts[key]}
          {@const w = p?.broken ? { word: 'Lost its network', tone: 'bad' } : partWords(p?.state)}
          <li>
            <div class="grow"><b>{name}</b><br /><span class="soft small">{help}</span></div>
            <div class="right"><Pill tone={w.tone} icon={w.tone === 'ok' ? 'check' : w.tone === 'bad' ? 'alert' : w.tone === 'busy' ? 'spinner' : 'pause'} text={w.word} />{#if partSince(s, key)}<span class="soft small">for {partSince(s, key)}</span>{/if}</div>
          </li>
        {/each}
      </ul>
    </section>
  </div>

  <section class="card stack">
    <div class="row between">
      <div>
        <h2>Safety checks</h2>
        <p class="soft">If one fails, the torrents stop at once. {s.checks.length ? `Last checked ${ago(s.checks[0].at)}.` : ''}</p>
      </div>
      <Btn small icon="refresh" disabled={s.phase === 'stopped'} onclick={async () => store.putState(await api.act(slug, 'check'))}>Check now</Btn>
    </div>
    {#if s.checks.length}<CheckList checks={s.checks} />{:else}<p class="soft">No checks yet. They run when the silo starts.</p>{/if}
  </section>

  <section class="card stack">
    <h2>Plug test</h2>
    <p>Turns off each way out on purpose, then tries to escape. It proves that nothing leaks. Torrents stop for a minute or two. Pause downloads first. Run it for every new silo and after updates.</p>
    <PlugTest {e} />
    {#if s.plug_test}<p class="soft small">Last test: {dateTime(s.plug_test.at)}</p>{/if}
  </section>
</div>

<style>
  .cols {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(min(100%, 22rem), 1fr));
    gap: 1rem;
    align-items: start;
  }
  .parts li {
    display: flex;
    gap: 1rem;
    align-items: center;
    padding: 0.5rem 0;
    border-bottom: 1px solid var(--line);
  }
  .parts li:last-child {
    border-bottom: 0;
    padding-bottom: 0;
  }
  .right {
    display: flex;
    flex-direction: column;
    align-items: flex-end;
    gap: 0.2rem;
    text-align: right;
  }
  li.row {
    flex-wrap: nowrap;
  }
</style>
