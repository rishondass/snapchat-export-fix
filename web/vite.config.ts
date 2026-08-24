import { defineConfig } from 'vite';
import react from '@vitejs/plugin-react';

// The production app is served by the Go binary, which embeds web/dist and
// serves it at "/". During development, all /api requests are proxied to the
// Go server running on :8080 (SSE passes through the plain http proxy fine).
export default defineConfig({
  plugins: [react()],
  build: {
    outDir: 'dist',
  },
  server: {
    proxy: {
      '/api': {
        target: 'http://localhost:8080',
        ws: false,
      },
    },
  },
});
