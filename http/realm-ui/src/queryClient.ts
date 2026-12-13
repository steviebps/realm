import { QueryClient } from '@tanstack/react-query';

/**
 * A query client as the app uses it: every query is refetched whenever the
 * page is shown again, and a failure is shown at once, never retried. The
 * app makes one; each test makes its own, so no test sees another's data.
 */
export const newQueryClient = () =>
  new QueryClient({
    defaultOptions: {
      queries: {
        refetchOnWindowFocus: 'always',
        refetchOnMount: 'always',
        refetchOnReconnect: 'always',
        retry: false,
        staleTime: Infinity,
      },
    },
  });
