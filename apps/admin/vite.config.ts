import { defineConfig, defaultClientConditions } from 'vite';
import vue from '@vitejs/plugin-vue';
export default defineConfig({
  plugins: [vue()],
  base: '/admin/',
  // Client dependencies must also work in the preview Worker. These packages
  // explicitly export a DOM-free worker implementation before their browser
  // implementation; retaining the client conditions keeps browser-only assets.
  resolve: { conditions: ['worker', ...defaultClientConditions] },
  worker: { format: 'es' },
  // tools/check-bundle-budget.mjs reads the emitted manifest so the per-route
  // budget in bundle-budget.json is measured, not guessed from filenames.
  build: { manifest: true },
  server: {
    proxy: {
      '/api': 'http://127.0.0.1:3000',
      '/_media': 'http://127.0.0.1:3000',
    },
  },
});
