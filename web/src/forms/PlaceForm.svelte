<script lang="ts">
  import { LANGS, zones } from '../lib/places';
  import Notice from '../ui/Notice.svelte';
  import Pick from '../ui/Pick.svelte';
  import Text from '../ui/Text.svelte';

  interface Props {
    storage: string[];
    timezone: string;
    lang: string;
    roots: Record<string, string>;
    bad?: Record<string, string>;
    /** Where downloads already are must not be taken away by accident. */
    fixed?: string[];
  }
  let { storage = $bindable(), timezone = $bindable(), lang = $bindable(), roots, bad = {}, fixed = [] }: Props = $props();
  const names = $derived(Object.keys(roots).sort());
  const langs = $derived<[string, string][]>(lang && !LANGS.some(([v]) => v === lang) ? [[lang, lang], ...LANGS] : LANGS);
  const id = $props.id();

  function flip(n: string, on: boolean) {
    storage = on ? [...storage, n] : storage.filter((x) => x !== n);
  }
  function first(n: string) {
    storage = [n, ...storage.filter((x) => x !== n)];
  }
</script>

<div class="stack loose">
  <fieldset aria-describedby="{id}h">
    <legend>Where downloads go</legend>
    <p class="hint gap" id="{id}h">The silo gets its own folder there. It can’t see anything else.</p>
    {#if !names.length}<Notice tone="warn">No storage is set up on the server yet.</Notice>{/if}
    <div class="stack tight">
      {#each names as n (n)}
        {@const on = storage.includes(n)}
        <div class="root row" class:on>
          <label class="row grow">
            <input type="checkbox" checked={on} onchange={(e) => flip(n, e.currentTarget.checked)} />
            <span class="grow"><b>{n}</b> <span class="soft mono break">{roots[n]}</span></span>
          </label>
          {#if on && storage.length > 1}
            {#if storage[0] === n}<span class="soft small">New downloads go here</span>
            {:else}<button type="button" class="btn small" onclick={() => first(n)}>Use for new downloads</button>{/if}
          {/if}
        </div>
        {#if !on && fixed.includes(n)}<Notice tone="warn">Torrents already stored on “{n}” will stop working until you turn it on again. No files are deleted.</Notice>{/if}
      {/each}
    </div>
    {#if bad.storage}<span class="err">{bad.storage}</span>{/if}
  </fieldset>

  <fieldset>
    <legend>What the silo’s browser says about itself</legend>
    <p class="hint gap">Match the country of the website address. A mismatch can look odd to a tracker.</p>
    <div class="two">
      <Text label="Time zone" bind:value={timezone} list={zones()} placeholder="Europe/Zurich" error={bad.timezone} />
      <Pick label="Language" bind:value={lang} options={langs} />
    </div>
  </fieldset>
</div>

<style>
  .gap {
    margin-bottom: 0.5rem;
  }
  .root {
    padding: 0.6rem 0.8rem;
    border: 1px solid var(--line2);
    border-radius: var(--r2);
  }
  .root.on {
    border-color: var(--accent);
    background: var(--accent-soft);
  }
  label {
    cursor: pointer;
    flex-wrap: nowrap;
  }
</style>
