<script lang="ts" module>
  const PATHS: Record<string, string> = {
    check: 'M5 12.5l4.5 4.5L19 7.5',
    x: 'M6 6l12 12M18 6L6 18',
    pause: 'M9 5v14M15 5v14',
    play: 'M8 5l11 7-11 7z',
    stop: 'M8.5 3h7L21 8.5v7L15.5 21h-7L3 15.5v-7z',
    square: 'M6 6h12v12H6z',
    spinner: 'M12 3a9 9 0 1 0 9 9',
    shield: 'M12 3l8 3v5c0 5-3.4 8.6-8 10-4.6-1.4-8-5-8-10V6zM9 9l6 6M15 9l-6 6',
    alert: 'M12 4L2.8 20h18.4zM12 10v4.5M12 17.2v.1',
    info: 'M12 3a9 9 0 1 0 0 18 9 9 0 0 0 0-18zM12 11v5.5M12 7.6v.1',
    clock: 'M12 3a9 9 0 1 0 0 18 9 9 0 0 0 0-18zM12 7v5l3.5 2',
    down: 'M12 4v15M6 13l6 6 6-6',
    up: 'M12 20V5M6 11l6-6 6 6',
    refresh: 'M20 11a8 8 0 1 0-2.3 6.3M20 5v6h-6',
    globe: 'M12 3a9 9 0 1 0 0 18 9 9 0 0 0 0-18zM3 12h18M12 3c3 3 3.5 6 3.5 9s-.5 6-3.5 9c-3-3-3.5-6-3.5-9S9 6 12 3z',
    swap: 'M7 4v16M3.5 7.5L7 4l3.5 3.5M17 20V4M13.5 16.5L17 20l3.5-3.5',
    silo: 'M5 10a7 7 0 0 1 14 0v10H5zM5 12h14M5 16h14',
    plus: 'M12 5v14M5 12h14',
    link: 'M10 14a4 4 0 0 0 6 .4l3-3a4 4 0 0 0-5.7-5.7l-1 1M14 10a4 4 0 0 0-6-.4l-3 3a4 4 0 0 0 5.7 5.7l1-1',
    branch: 'M7 3v12M7 15a3 3 0 1 0 0 6 3 3 0 0 0 0-6zM17 3a3 3 0 1 0 0 6 3 3 0 0 0 0-6zM17 9c0 5-10 3-10 7',
    list: 'M8 6h13M8 12h13M8 18h13M3.5 6v.1M3.5 12v.1M3.5 18v.1',
    gear: 'M12 9a3 3 0 1 0 0 6 3 3 0 0 0 0-6zM12 2.5v3M12 18.5v3M21.5 12h-3M5.5 12h-3M18.7 5.3l-2.1 2.1M7.4 16.6l-2.1 2.1M18.7 18.7l-2.1-2.1M7.4 7.4L5.3 5.3',
    copy: 'M9 9h11v11H9zM5 15H4V4h11v1',
    eye: 'M2 12s3.6-6.5 10-6.5S22 12 22 12s-3.6 6.5-10 6.5S2 12 2 12zM12 9.2a2.8 2.8 0 1 0 0 5.6 2.8 2.8 0 0 0 0-5.6z',
    eyeoff: 'M4 4l16 16M6.5 6.9C3.6 8.8 2 12 2 12s3.600 6.500 10 6.500c1.800 0 3.300-.5 4.600-1.200M10 5.700c.6-.1 1.300-.2 2-.2 6.400 0 10 6.500 10 6.500s-.8 1.500-2.400 3',
    trash: 'M4 7h16M9 7V4h6v3M6 7l1 13h10l1-13M10 11v5M14 11v5',
    lock: 'M6 11h12v9H6zM8.500 11V8a3.500 3.500 0 0 1 7 0v3',
    full: 'M4 9V4h5M20 9V4h-5M4 15v5h5M20 15v5h-5',
    plug: 'M9 3v5M15 3v5M6.500 8h11v3a5.500 5.500 0 0 1-11 0zM12 16.500V21',
    logout: 'M10 4H5v16h5M9 12h11M16 8l4 4-4 4',
    back: 'M19 12H5M11 6l-6 6 6 6',
    file: 'M6 3h8l4 4v14H6zM14 3v4h4',
    search: 'M11 4a7 7 0 1 0 0 14 7 7 0 0 0 0-14zM16 16l5 5',
  };
</script>

<script lang="ts">
  let { name, size = 18 }: { name: string; size?: number } = $props();
</script>

<svg
  class:spin={name === 'spinner'}
  width={size}
  height={size}
  viewBox="0 0 24 24"
  fill="none"
  stroke="currentColor"
  stroke-width="2"
  stroke-linecap="round"
  stroke-linejoin="round"
  aria-hidden="true"
  focusable="false"
>
  <path d={PATHS[name] ?? PATHS.info} />
</svg>

<style>
  svg {
    flex: none;
    display: block;
  }
</style>
