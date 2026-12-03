<script lang="ts">
  import { api } from '../lib/api';
  import { plural, ratio, speed } from '../lib/format';
  import { link } from '../lib/router.svelte';
  import { limitWords } from '../lib/speed';
  import { store } from '../lib/store.svelte';
  import { reminders, webExitWords } from '../lib/words';
  import type { Entry } from '../lib/types';
  import Btn from '../ui/Btn.svelte';
  import Icon from '../ui/Icon.svelte';
  import Phase from '../ui/Phase.svelte';

  let { e }: { e: Entry } = $props();
  const s = $derived(e.state);
  const todo = $derived(reminders(e));
  const trouble = $derived(s.phase === 'blocked' || s.phase === 'failed');
  const max = $derived(e.silo.limits);
  const off = $derived(s.phase === 'stopped');
</script>

<article class="card stack">
  <div class="row between top">
    <div class="grow">
      <h2><a href={link('silo', e.silo.slug)}>{e.silo.name}</a></h2>
      <p class="soft small break">{e.silo.domains.join(', ')}</p>
    </div>
    <Phase phase={s.phase} />
  </div>

  {#if trouble && s.reason}
    <p class="reason t-{s.phase === 'blocked' ? 'bad' : 'warn'}">{s.reason}</p>
  {/if}

  <dl class="exits">
    <div>
      <dt><Icon name="globe" size={16} />Website</dt>
      <dd><span class="mono" class:soft={!s.web_ip}>{s.web_ip || (off ? 'off' : 'not known')}</span><span class="soft small">{webExitWords(e.silo)}</span></dd>
    </div>
    <div>
      <dt><Icon name="swap" size={16} />Torrents</dt>
      <dd><span class="mono" class:soft={!s.torrent_ip}>{s.torrent_ip || (off ? 'off' : 'not known')}</span><span class="soft small">{s.port ? `open port ${s.port}` : 'no open port'}</span></dd>
    </div>
  </dl>

  <dl class="figures num">
    <div><dt>Down</dt><dd>{speed(s.down_speed)}{#if max.down_kib}<span class="soft limit">{limitWords(max.down_kib)}</span>{/if}</dd></div>
    <div><dt>Up</dt><dd>{speed(s.up_speed)}{#if max.up_kib}<span class="soft limit">{limitWords(max.up_kib)}</span>{/if}</dd></div>
    <div><dt>Ratio</dt><dd title="uploaded ÷ downloaded">{ratio(s.ratio)}</dd></div>
    <div><dt>Torrents</dt><dd>{s.torrents}</dd></div>
  </dl>

  {#if todo.length}
    <ul class="todo" aria-label={plural(todo.length, 'reminder')}>
      {#each todo as r (r.text)}
        <li class="t-{r.tone}"><span class="tone"><Icon name={r.tone === 'info' ? 'info' : 'alert'} size={16} /></span><a href={link('silo', e.silo.slug, r.tab)}>{r.text}</a></li>
      {/each}
    </ul>
  {/if}

  <div class="row foot">
    {#if off}
      <Btn small kind="primary" icon="play" onclick={async () => store.putState(await api.act(e.silo.slug, 'start'))}>Start</Btn>
    {:else}
      <Btn small icon="square" onclick={async () => store.putState(await api.act(e.silo.slug, 'stop'))}>Stop</Btn>
    {/if}
    <a class="btn small" href={link('silo', e.silo.slug, 'torrents')}>Torrents</a>
    <a class="btn small" href={link('silo', e.silo.slug, 'browser')}>Browser</a>
  </div>
</article>

<style>
  .card {
    gap: 0.9rem;
  }
  .top {
    align-items: flex-start;
    flex-wrap: nowrap;
  }
  h2 a {
    color: var(--ink);
    text-decoration: none;
  }
  h2 a:hover {
    text-decoration: underline;
  }
  .reason {
    padding: 0.5rem 0.75rem;
    border-radius: var(--r2);
    background: var(--bgc);
    font-size: 0.9375rem;
  }
  dl {
    margin: 0;
  }
  dd {
    margin: 0;
  }
  .exits {
    background: var(--sunk);
    border-radius: var(--r2);
    padding: 0.25rem 0.75rem;
  }
  .exits > div {
    display: grid;
    grid-template-columns: 6.25rem 1fr;
    align-items: baseline;
    padding: 0.45rem 0;
  }
  .exits > div + div {
    border-top: 1px solid var(--line);
  }
  .exits dt {
    display: flex;
    align-items: center;
    gap: 0.4rem;
    align-self: start;
    padding-top: 0.05rem;
    font-weight: 600;
    font-size: 0.9375rem;
  }
  .exits dd {
    display: flex;
    flex-direction: column;
    min-width: 0;
    overflow-wrap: anywhere;
  }
  .figures {
    display: grid;
    grid-template-columns: repeat(4, auto);
    justify-content: space-between;
    gap: 0.5rem;
  }
  .figures dt {
    font-size: 0.8125rem;
    color: var(--ink2);
  }
  .figures dd {
    font-weight: 600;
    white-space: nowrap;
  }
  .limit {
    display: block;
    font-size: 0.8125rem;
    font-weight: 400;
  }
  .todo {
    display: flex;
    flex-direction: column;
    gap: 0.25rem;
    font-size: 0.9375rem;
  }
  .todo li {
    display: flex;
    gap: 0.5rem;
    align-items: flex-start;
  }
  .todo .tone {
    padding-top: 0.25rem;
  }
  .todo a {
    color: var(--ink);
    text-decoration-color: var(--line2);
  }
  .foot {
    margin-top: auto;
  }
</style>
