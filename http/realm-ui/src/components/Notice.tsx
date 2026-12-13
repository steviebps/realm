import type { ReactNode } from 'react';

/** A warning about how the server is set up, which only its config can change. */
export const Notice = ({ children }: { children: ReactNode }) => (
  <p className="max-w-3xl rounded-lg border border-yellow-300 bg-yellow-50 p-3 text-sm text-yellow-800 dark:border-yellow-800 dark:bg-gray-800 dark:text-yellow-300">
    {children}
  </p>
);
