// Runs before each component test file (the dom project in vitest.config.ts).
import { cleanup } from '@testing-library/react';
import { afterEach } from 'vitest';

// Testing Library unmounts after each test by itself only under a runner
// with global hooks, and tells React it runs in a test the same way.
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
afterEach(() => {
  cleanup();
  localStorage.clear();
});
