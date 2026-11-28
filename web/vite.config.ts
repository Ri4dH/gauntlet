import { defineConfig } from 'vitest/config';

// The UI is built into web/dist and embedded in the gauntlet binary
// (web/embed.go). `npm run dev` proxies the API to a running `gauntlet serve`.
export default defineConfig({
  base: '/',
  publicDir: false,
  oxc: { jsx: { runtime: 'automatic', importSource: 'preact' } },
  build: { outDir: 'dist', emptyOutDir: true, assetsInlineLimit: 0, chunkSizeWarningLimit: 2000 },
  server: {
    proxy: {
      '/api': 'http://127.0.0.1:7420',
      '/ws': { target: 'ws://127.0.0.1:7420', ws: true },
    },
  },
  test: { environment: 'node', include: ['src/**/*.test.ts'] },
});
