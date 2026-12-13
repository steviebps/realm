import { MutationCache, QueryClient } from '@tanstack/react-query';

/**
 * A query client as the app uses it: every query is refetched whenever the
 * page is shown again, and a failure is shown at once, never retried. A
 * change the server refuses reads who is signed in again: the refusal may
 * come from a role that changed, or from an access log that failed its
 * checks, which admins are shown. The app makes one; each test makes its
 * own, so no test sees another's data.
 */
export const newQueryClient = () => {
  const client: QueryClient = new QueryClient({
    mutationCache: new MutationCache({
      onError: () => void client.invalidateQueries({ queryKey: ['me'] }),
    }),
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
  return client;
};
