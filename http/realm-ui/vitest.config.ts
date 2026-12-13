import { defineConfig } from 'vitest/config';
import { reactPlugins } from './vite.config.ts';

// The tests take only the React plugins from vite.config.ts, so components
// run as the build compiles them, without the dev server's and the build's
// own plugins. A .test.ts file tests code that needs no DOM, in Node; a
// .test.tsx file renders components, in jsdom.
export default defineConfig({
  plugins: reactPlugins(),
  test: {
    // each test starts with the page's own fetch, confirm, and so on (see FakeRealm.install)
    unstubGlobals: true,
    restoreMocks: true,
    // A jsdom worker needs a few hundred MB: a test that runs away fails at the
    // heap limit instead of taking the machine's memory, and few run at once.
    execArgv: ['--max-old-space-size=768'],
    maxWorkers: 4,
    projects: [
      {
        test: {
          name: 'unit',
          include: ['src/**/*.test.ts'],
          environment: 'node',
        },
      },
      {
        test: {
          name: 'dom',
          include: ['src/**/*.test.tsx'],
          environment: 'jsdom',
          setupFiles: ['src/test/setup.ts'],
        },
      },
    ],
  },
});
