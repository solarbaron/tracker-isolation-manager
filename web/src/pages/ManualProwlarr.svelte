<script lang="ts">
  import type { ArrProwlarr } from '../lib/types';
  import Text from '../ui/Text.svelte';

  interface Props {
    /** saved is the address the server has. */
    prow: ArrProwlarr & { key: string; saved: string };
    badUrl: (u: string) => string;
  }
  let { prow = $bindable(), badUrl }: Props = $props();

  // With an old compose.yml, TIM can’t find its own Prowlarr: an empty address
  // would only throw the stored one and its key away.
  const hint = $derived(
    prow.can_auto
      ? 'Leave empty to use the Prowlarr that comes with TIM.'
      : (prow.saved ? 'Don’t empty this: TIM would forget Prowlarr and its key. ' : '') + 'TIM can set Prowlarr up by itself once you update compose.yml.',
  );
</script>

<fieldset>
  <legend>Prowlarr</legend>
  <div class="two">
    <Text label="Address" mono bind:value={prow.url} placeholder="http://prowlarr:9696" error={badUrl(prow.url)} {hint} />
    <Text label="API key" secret mono bind:value={prow.key} saved={prow.has_key} />
  </div>
</fieldset>

<style>
  fieldset {
    display: flex;
    flex-direction: column;
    gap: 0.5rem;
    padding-bottom: 1.25rem;
    border-bottom: 1px solid var(--line);
  }
  @media (min-width: 641px) {
    .two {
      grid-template-columns: 1fr 1fr;
    }
  }
  legend {
    font-size: 1.0625rem;
  }
</style>
