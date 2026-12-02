import { defineConfig } from 'vite';
import { svelte } from '@sveltejs/vite-plugin-svelte';
import { mockApi } from './mock/mock.ts';

// TIM_API=http://localhost:8420 npm run dev  -> talk to a real controller
// npm run dev                                -> use the pretend one in mock/
const real = process.env.TIM_API;

export default defineConfig(({ command }) => ({
  plugins: [svelte(), ...(command === 'serve' && !real ? [mockApi()] : [])],
  build: {
    target: 'es2022',
    assetsInlineLimit: 0,
    modulePreload: { polyfill: false },
    sourcemap: false,
  },
  server: {
    proxy: real ? { '/api': real, '/silo': { target: real, ws: true } } : undefined,
  },
}));
