<script lang="ts">
  import type { Finding } from '../lib/types';
  import Pill from './Pill.svelte';

  let { findings }: { findings: Finding[] } = $props();

  const LEVEL: Record<string, [string, string, string]> = {
    alarm: ['bad', 'alert', 'Danger'], error: ['bad', 'alert', 'Danger'], bad: ['bad', 'alert', 'Danger'],
    warn: ['warn', 'alert', 'Warning'], warning: ['warn', 'alert', 'Warning'],
    ok: ['ok', 'check', 'Good'], info: ['info', 'info', 'Note'],
  };
  const level = (l: string) => LEVEL[l] ?? LEVEL.info;
</script>

<ul>
  {#each findings as f, i (i)}
    {@const l = level(f.level)}
    <li>
      <Pill tone={l[0]} icon={l[1]} text={l[2]} />
      <div class="grow">{#if f.where}<b>{f.where}:</b>{' '}{/if}{f.text}{#if f.fix}<br /><span class="soft small">“Apply settings” fixes this.</span>{/if}</div>
    </li>
  {/each}
</ul>

<style>
  li {
    display: flex;
    gap: 0.75rem;
    align-items: flex-start;
    padding: 0.6rem 0;
    border-bottom: 1px solid var(--line);
  }
  li:last-child {
    border-bottom: 0;
  }
  @media (max-width: 640px) {
    li {
      flex-direction: column;
      gap: 0.35rem;
    }
  }
</style>
