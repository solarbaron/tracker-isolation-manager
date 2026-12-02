<script lang="ts">
  import { untrack } from 'svelte';
  import { api, message } from '../lib/api';
  import { link } from '../lib/router.svelte';
  import type { Connect } from '../lib/types';
  import CopyRow from '../ui/CopyRow.svelte';
  import Loading from '../ui/Loading.svelte';
  import Notice from '../ui/Notice.svelte';

  let { slug }: { slug: string } = $props();
  let c = $state.raw<Connect | null>(null);
  let error = $state('');
  untrack(() => api.connect(slug)).then((x) => (c = x), (x) => (error = message(x)));
</script>

<div class="stack loose">
  <Notice tone="info"><p>TIM can fill all of this in for you on the <a href={link('connections')}>Connections</a> page. Use the values below only to do it by hand.</p></Notice>
  {#if error}<Notice tone="bad">{error}</Notice>
  {:else if !c}<Loading />
  {:else}
    <section class="card stack">
      <div>
        <h2>For Sonarr, Radarr and Lidarr</h2>
        <p class="soft">Add it as a download client of the kind “qBittorrent”. TIM looks at every torrent first and refuses the ones that belong to another tracker.</p>
      </div>
      <div>
        <CopyRow label="Host" value={c.guard.host} />
        <CopyRow label="Port" value={c.guard.port} />
        <CopyRow label="URL base" value={c.guard.url_base} />
        <CopyRow label="User name" value={c.guard.user} />
        <CopyRow label="Password" value={c.guard.password} secret />
      </div>
    </section>
    <section class="card stack">
      <div>
        <h2>For Prowlarr</h2>
        <p class="soft">Add it under Indexers as a proxy of the kind “HTTP”, and give it and the tracker the same tag. It only reaches this one tracker.</p>
      </div>
      <div>
        <CopyRow label="Host" value={c.proxy.host} />
        <CopyRow label="Port" value={c.proxy.port} />
        <CopyRow label="User name" value={c.proxy.user} />
        <CopyRow label="Password" value={c.proxy.password} secret />
      </div>
    </section>
  {/if}
</div>
