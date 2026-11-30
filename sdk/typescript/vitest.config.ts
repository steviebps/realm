import { defineConfig } from 'vitest/config';

export default defineConfig({
  test: {
    // lets tests poll every few milliseconds (see test/setup.ts)
    setupFiles: ['test/setup.ts'],
  },
});
