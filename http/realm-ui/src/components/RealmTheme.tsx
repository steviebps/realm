import type { ReactNode } from 'react';
import { ThemeProvider } from 'flowbite-react';
import { realmApplyTheme, realmTheme } from '../theme';

/** Gives the Flowbite components below it realm's look. */
export const RealmTheme = ({ children }: { children: ReactNode }) => (
  <ThemeProvider theme={realmTheme} applyTheme={realmApplyTheme}>
    {children}
  </ThemeProvider>
);
