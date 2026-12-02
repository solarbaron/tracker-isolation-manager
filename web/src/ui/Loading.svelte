<script lang="ts">
  import Icon from './Icon.svelte';
  let { text = 'Loading…' }: { text?: string } = $props();
</script>

<p class="row soft" role="status"><Icon name="spinner" />{text}</p>
