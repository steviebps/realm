// Renders the UI for component tests, against a FakeRealm (see server.ts).
import type { ReactNode } from 'react';
import { render } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter } from 'react-router-dom';
import { App } from '../App.tsx';
import { RealmTheme } from '../components/RealmTheme.tsx';
import type { Me } from '../models/response.ts';
import { newQueryClient } from '../queryClient.ts';
import { SessionContext } from '../session.ts';
import { defined } from './defined.ts';
import { anonymous } from './server.ts';

/** Renders the whole UI at url, a path below /ui (such as /prod/), as the browser would open it. */
export const renderApp = (url = '/') => {
  window.history.replaceState(null, '', '/ui' + url);
  const user = userEvent.setup();
  return { user, ...render(<App queryClient={newQueryClient()} />) };
};

/**
 * Renders ui as the app renders its components: with a query client of its own, a router at url, and the session
 * of me.
 */
export const renderWithApp = (ui: ReactNode, { me = anonymous, url = '/' }: { me?: Me; url?: string } = {}) => {
  const user = userEvent.setup();
  const queryClient = newQueryClient();
  // a wrapper, so that rerender keeps the providers
  const wrapper = ({ children }: { children: ReactNode }) => (
    <RealmTheme>
      <QueryClientProvider client={queryClient}>
        <MemoryRouter initialEntries={[url]}>
          <SessionContext.Provider value={me}>{children}</SessionContext.Provider>
        </MemoryRouter>
      </QueryClientProvider>
    </RealmTheme>
  );
  return { user, ...render(ui, { wrapper }) };
};

/** The element control shows and hides: the one its aria-controls names, which must be on the page. */
export const controlledBy = (control: HTMLElement) =>
  defined(document.getElementById(control.getAttribute('aria-controls') ?? ''));
