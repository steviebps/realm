import type { ReactNode } from 'react';

/** A warning about how the server is set up, which only its config can change. */
export const Notice = ({ children }: { children: ReactNode }) => (
  <p className="max-w-3xl rounded border border-yellow p-3 text-sm">{children}</p>
);
