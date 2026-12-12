import { defineConfig } from 'vitest/config';

// Test-only configuration: deliberately separate from vite.config.ts so the
// PWA plugin (and its service-worker generation) never runs during tests.
// Node environment is sufficient — the tested modules are pure utilities.
export default defineConfig({
  test: {
    environment: 'node',
    include: ['src/**/*.test.{ts,tsx}'],
    reporters: 'default',
  },
});
