<script lang="ts">
  import { untrack } from 'svelte';
  import { api } from '../lib/api';
  import { speed } from '../lib/format';
  import { limitText, readLimit } from '../lib/speed';
  import { said, store } from '../lib/store.svelte';
  import type { Entry } from '../lib/types';
  import Btn from '../ui/Btn.svelte';
  import Text from '../ui/Text.svelte';

  let { e }: { e: Entry } = $props();
  const now = $derived(e.silo.limits);

  let down = $state('');
  let up = $state('');
  // Nothing typed yet: follow the server.
  let typed = $state(false);
  $effect(() => {
    const { down_kib, up_kib } = now;
    untrack(() => {
      if (typed) return;
      down = limitText(down_kib);
      up = limitText(up_kib);
    });
  });

  const d = $derived(readLimit(down, now.down_kib));
  const u = $derived(readLimit(up, now.up_kib));
  const changed = $derived(d.kib !== now.down_kib || u.kib !== now.up_kib);

  async function save() {
    // Only the limits are sent, so nothing else can change or restart.
    store.put(await api.updateSilo(e.silo.slug, { limits: { down_kib: d.kib, up_kib: u.kib } }));
    typed = false;
    down = limitText(now.down_kib);
    up = limitText(now.up_kib);
    said('Speed limits saved');
  }
</script>

<section class="card stack">
  <div>
    <h2>Speed</h2>
    <p class="soft">How fast this silo’s torrents may go. It has its own save button, works at once, and nothing restarts.</p>
  </div>
  <div class="two">
    <Text label="Download limit (MB/s)" inputmode="decimal" bind:value={down} placeholder="No limit" maxlength={10} error={d.error} hint="Empty = no limit. 1 MB/s is 8 Mbit/s." oninput={() => (typed = true)} />
    <Text label="Upload limit (MB/s)" inputmode="decimal" bind:value={up} placeholder="No limit" maxlength={10} error={u.error} hint="Empty = no limit. A low limit makes it harder to keep a good ratio." oninput={() => (typed = true)} />
  </div>
  <div class="row">
    <Btn kind="primary" disabled={!changed || !!d.error || !!u.error} onclick={save}>Save speed</Btn>
    <span class="soft small num">Now: {speed(e.state.down_speed)} down, {speed(e.state.up_speed)} up</span>
  </div>
</section>
