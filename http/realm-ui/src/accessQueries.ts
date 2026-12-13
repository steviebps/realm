import { infiniteQueryOptions, useInfiniteQuery, type QueryClient } from '@tanstack/react-query';
import { getAccessLog } from './api';

/**
 * The query keys of what the access log decides: the log itself, the API keys, and the grants. Each change to it (a
 * key created or revoked, a grant added or removed, a repair) reads them all again with invalidateAccess.
 */
export const accessKeys = {
  all: ['access'],
  log: ['access', 'log'],
  keys: ['access', 'keys'],
  grants: ['access', 'grants'],
} as const;

/** Reads everything the access log decides again, after a change to it, or one refused (which may be refused because of it). */
export const invalidateAccess = (queryClient: QueryClient) =>
  void queryClient.invalidateQueries({ queryKey: accessKeys.all });

const accessLog = infiniteQueryOptions({
  queryKey: accessKeys.log,
  queryFn: ({ pageParam }) => getAccessLog(pageParam),
  initialPageParam: 0,
  // a page holds the entries before the oldest one shown, until the first
  getNextPageParam: (last) => {
    const oldest = last.entries.length > 0 ? last.entries[last.entries.length - 1].seq : 0;
    return oldest > 1 ? oldest : undefined;
  },
});

/** The access log, newest first, a page at a time. */
export const useAccessLog = () => useInfiniteQuery(accessLog);

/** Whether the server signs its access log, without which it keeps no stored grants; undefined until it is read. */
export const useAccessLogSigned = () => useInfiniteQuery({ ...accessLog, select: (log) => log.pages[0].signed }).data;
