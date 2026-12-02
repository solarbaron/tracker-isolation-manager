<script lang="ts">
  import { phaseOf } from '../lib/words';
  import Pill from './Pill.svelte';
  let { phase }: { phase: string } = $props();
  const p = $derived(phaseOf(phase));
</script>

<Pill tone={p.tone} icon={p.icon} text={p.word} />
