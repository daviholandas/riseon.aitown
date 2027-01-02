import react from '@vitejs/plugin-react';
import { defineConfig } from 'vite';

// The dispatcher serves dist/ with "default-src 'self'": nothing inline and no data: URL may come out of the build.
export default defineConfig({
  plugins: [react()],
  build: {
    assetsInlineLimit: 0,
    modulePreload: { polyfill: false },
    sourcemap: false,
  },
  server: {
    // `node dev/server.mjs` answers the API while Vite serves the sources.
    proxy: { '/api': { target: 'http://127.0.0.1:4173', changeOrigin: true } },
  },
});
