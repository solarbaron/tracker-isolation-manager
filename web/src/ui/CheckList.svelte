<script lang="ts">
  import { checkWords } from '../lib/words';
  import type { Check } from '../lib/types';
  import Pill from './Pill.svelte';
  let { checks }: { checks: Check[] } = $props();
</script>

<ul>
  {#each checks as c, i (c.name + i)}
    {@const [name, help] = checkWords(c.name)}
    <li>
      <div class="grow"><b>{name}</b>{#if help}<span class="soft small">{help}</span>{/if}{#if c.detail}<span class="small break" class:bad={!c.ok}>{c.detail}</span>{/if}</div>
      <Pill tone={c.ok ? 'ok' : 'bad'} icon={c.ok ? 'check' : 'x'} text={c.ok ? 'Passed' : 'Failed'} />
    </li>
  {/each}
</ul>

<style>
  li {
    display: flex;
    gap: 1rem;
    align-items: flex-start;
    padding: 0.6rem 0;
    border-bottom: 1px solid var(--line);
  }
  li:last-child {
    border-bottom: 0;
    padding-bottom: 0;
  }
  .grow {
    display: flex;
    flex-direction: column;
  }
  .bad {
    color: var(--bad);
    font-weight: 600;
  }
</style>
