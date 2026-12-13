import { defineConfig } from 'vite';
import react from '@vitejs/plugin-react';

// In development, run termvimd with remote access enabled on port 7681 and
// open the Vite dev server; API and WebSocket calls are proxied to the core.
// Note: the core's Host/Origin checks expect 127.0.0.1:7681, so the proxy
// rewrites both.
export default defineConfig({
  plugins: [react()],
  build: {
    outDir: 'dist',
    sourcemap: false,
    target: 'es2022',
    chunkSizeWarningLimit: 1200,
  },
  server: {
    port: 5173,
    proxy: {
      '/api': { target: 'http://127.0.0.1:7681', changeOrigin: true, headers: { origin: 'http://127.0.0.1:7681' } },
      '/ws': { target: 'ws://127.0.0.1:7681', ws: true, changeOrigin: true, headers: { origin: 'http://127.0.0.1:7681' } },
    },
  },
  test: {
    environment: 'jsdom',
    include: ['src/**/*.test.{ts,tsx}'],
  },
});
