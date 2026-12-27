import type {
  AccessLogEntry,
  AccessLogPage,
  ApiKey,
  Catalog,
  Chamber,
  CreatedKey,
  Lineage,
  ListedGrant,
  Me,
  NewGrant,
  NewKey,
  Revision,
  StoredGrant,
  WireChamber,
} from './models/response.ts';
import { withoutNullFlags } from './utils/flags.ts';
import { encodePath, ensureTrailingSlash } from './utils/path.ts';
import { nullFlagsIn, type NullFlag } from './utils/provenance.ts';
import { messageOf } from './utils/strings.ts';

const ACTOR_KEY = 'realm.actor';

/** The name recorded in change history when the server has no sign-in. Stored per browser. */
export const getActor = (): string => {
  try {
    return localStorage.getItem(ACTOR_KEY) ?? '';
  } catch {
    return '';
  }
};

export const setActor = (actor: string) => {
  try {
    localStorage.setItem(ACTOR_KEY, actor);
  } catch {
    // storage unavailable: the actor is simply not remembered
  }
};

/** Thrown when a save is rejected because the chamber changed underneath the editor. */
export class ConflictError extends Error {
  constructor() {
    super('This chamber was changed by someone else since you opened it.');
  }
}

/** Thrown when the server needs the user to sign in (again). */
export class UnauthorizedError extends Error {
  constructor() {
    super('Your session has ended. Sign in again to continue.');
  }
}

/** Thrown when the caller may not do what a request asks, such as read a chamber outside their paths. */
export class ForbiddenError extends Error {}

/** Dispatched on window whenever a request is refused for lack of a session. */
export const UNAUTHORIZED_EVENT = 'realm:unauthorized';

/** The error a failed response carries: by its status, with the server's message. */
const errorFrom = async (res: Response) => {
  if (res.status === 401) {
    window.dispatchEvent(new Event(UNAUTHORIZED_EVENT));
    return new UnauthorizedError();
  }
  if (res.status === 412) {
    return new ConflictError();
  }
  const Failure = res.status === 403 ? ForbiddenError : Error;
  try {
    const body = (await res.json()) as { errors?: string[] };
    return new Failure(body.errors?.join('; ') || res.statusText);
  } catch {
    return new Failure(res.statusText);
  }
};

export type RequestOptions<T> = {
  method?: 'GET' | 'POST' | 'DELETE';
  /** Sent as JSON. A POST also says who makes the change (see getActor). */
  body?: unknown;
  headers?: Record<string, string>;
  /** The failure statuses the caller expects, each with the data to return for it instead of throwing. */
  orElse?: Partial<Record<number, T>>;
};

/**
 * What a request returned: the data in the response's envelope (undefined when it has none) or the fallback for its
 * status, its ETag, and its status.
 */
export type Reply<T> = { data: T; etag: string | null; status: number };

/**
 * Sends a request to realm's API. It returns the data the response carries, or the data `orElse` gives for its
 * status. Any other failure throws the error the response carries: an UnauthorizedError for a 401 (after
 * dispatching UNAUTHORIZED_EVENT), a ForbiddenError for a 403, a ConflictError for a 412, and an Error with the
 * server's message otherwise.
 */
export const request = async <T>(url: string, options: RequestOptions<T> = {}): Promise<Reply<T>> => {
  const { method = 'GET', body, headers, orElse } = options;
  // eslint-disable-next-line no-restricted-globals -- the one place the UI calls the API
  const res = await fetch(url, {
    method,
    ...(body === undefined ? {} : { body: JSON.stringify(body) }),
    headers: {
      ...(body === undefined ? {} : { 'Content-Type': 'application/json' }),
      // the server records an unset actor as anonymous
      ...(method === 'POST' && getActor() ? { 'X-Realm-Actor': getActor() } : {}),
      ...headers,
    },
  });
  const etag = res.headers.get('ETag');
  if (!res.ok) {
    if (orElse && res.status in orElse) {
      return { data: orElse[res.status] as T, etag, status: res.status };
    }
    throw await errorFrom(res);
  }
  // a write's response may have no body, or a null one
  const text = res.status === 204 ? '' : await res.text();
  const envelope = text ? (JSON.parse(text) as { data?: T } | null) : null;
  return { data: envelope?.data as T, etag, status: res.status };
};

const apiURL = (route: string, path: string, query = '') =>
  `/v1/${route}${encodePath(ensureTrailingSlash(path))}${query}`;
const chamberURL = (path: string, query = '') => apiURL('chambers', path, query);
const historyURL = (path: string, query = '') => apiURL('history', path, query);

/** The names below path; none when nothing is stored there (404). Any other failure is thrown. */
export const listChambers = async (path: string): Promise<string[]> =>
  (await request<string[] | undefined>(chamberURL(path, '?list=true'), { orElse: { 404: [] } })).data ?? [];

export type LoadedChamber = {
  /** The chamber as stored at this path; this is what gets edited. */
  own: Chamber | null;
  etag: string | null;
  /** The chamber and the parent chambers it inherits from, or null when they could not be loaded. */
  lineage: Lineage | null;
  /** Why the lineage could not be loaded. */
  lineageError: Error | null;
  /** The flags the stored chamber writes as null, which own leaves out and saving it removes. */
  nullFlags: NullFlag[];
};

const OLDER_SERVER = "This server doesn't report where inherited flags come from. Update it to see parent chambers.";

const NOTHING: LoadedChamber = { own: null, etag: null, lineage: null, lineageError: null, nullFlags: [] };

/**
 * Reads the lineage of the chamber at path (`?inherit=layers`), with the ETag of the chamber as stored. A missing
 * chamber reads as null. Any other failure is returned, not thrown, so that the chamber stays editable without its
 * lineage.
 */
const readLineage = async (
  path: string
): Promise<(Pick<LoadedChamber, 'lineage' | 'lineageError'> & { etag: string | null }) | null> => {
  let reply: Reply<Lineage | null | undefined>;
  try {
    reply = await request<Lineage | null | undefined>(chamberURL(path, '?inherit=layers'), {
      orElse: { 404: undefined },
    });
  } catch (err) {
    return { lineage: null, lineageError: err instanceof Error ? err : new Error(messageOf(err)), etag: null };
  }
  const { data: lineage, etag, status } = reply;
  if (status === 404) {
    return null;
  }
  // A server that predates ?inherit=layers answers with the inherited chamber instead.
  if (typeof lineage?.inheritable !== 'boolean' || !Array.isArray(lineage.layers) || lineage.layers.length === 0) {
    return { lineage: null, lineageError: new Error(OLDER_SERVER), etag };
  }
  return { lineage, lineageError: null, etag };
};

/**
 * The chamber own, read with etag, and its lineage, as the UI holds them: without the flags written as null, which
 * writes refuse, and with what removing those own writes changes, as saving it does.
 */
const loaded = (
  own: WireChamber | null | undefined,
  etag: string | null,
  { lineage, lineageError }: Pick<LoadedChamber, 'lineage' | 'lineageError'>
): LoadedChamber => ({
  own: withoutNullFlags(own),
  etag,
  lineage: lineage && {
    ...lineage,
    layers: lineage.layers.map((l) => (l.rules ? { ...l, rules: withoutNullFlags({ rules: l.rules })?.rules } : l)),
  },
  lineageError,
  nullFlags: nullFlagsIn(own, lineage),
});

/**
 * Loads the chamber at path for editing: as stored, with its ETag, and the lineage it inherits from, all from one
 * read when the server sends the ETag with the lineage. Otherwise (an older server, a chamber that cannot be parsed,
 * or a lineage that fails to load) it also reads the chamber on its own, and the lineage may then be from another
 * moment.
 */
export const getChamber = async (path: string): Promise<LoadedChamber> => {
  const read = await readLineage(path);
  if (read === null) {
    return NOTHING;
  }
  const { etag, ...lineage } = read;
  const here = lineage.lineage?.layers[0];
  if (etag && here?.status === 'ok') {
    return loaded({ rules: here.rules ?? {} }, etag, lineage);
  }
  const own = await request<WireChamber | null | undefined>(chamberURL(path, '?inherit=false'), {
    orElse: { 404: undefined },
  });
  if (own.status === 404) {
    return NOTHING;
  }
  return loaded(own.data, own.etag, lineage);
};

/**
 * Replaces the chamber at path. Pass the ETag it was loaded with, or null to create it. A ConflictError says the
 * chamber changed (or was created) since.
 */
export const saveChamber = async (path: string, chamber: Chamber, etag: string | null) => {
  await request(chamberURL(path), {
    method: 'POST',
    body: chamber,
    headers: etag ? { 'If-Match': etag } : { 'If-None-Match': '*' },
  });
};

export const createChamber = (path: string) => saveChamber(path, { rules: {} }, null);

export const getHistory = async (path: string) => (await request<Revision[] | undefined>(historyURL(path))).data ?? [];

export const getRevision = async (path: string, revision: number): Promise<Revision> => {
  const { data: rev } = await request<Revision & { chamber?: WireChamber | null }>(
    historyURL(path, `?revision=${revision}`)
  );
  return { ...rev, chamber: withoutNullFlags(rev.chamber) };
};

/**
 * The attribute catalog's labels. A caller who may not read the catalog (403) gets none, as labels are optional;
 * any other failure is thrown.
 */
export const getCatalog = async (): Promise<Catalog> =>
  (await request<Catalog | undefined>('/v1/catalog', { orElse: { 403: {} } })).data ?? {};

export const getMe = async () => (await request<Me>('/v1/auth/me')).data;

/** Where to send the browser to sign in with a provider, returning here afterwards. */
export const signInURL = (provider: string) =>
  `/v1/auth/login/${encodeURIComponent(provider)}?returnTo=${encodeURIComponent(window.location.pathname + window.location.search)}`;

/** Ends the session. An error status is ignored: the caller reloads who is signed in either way. */
export const signOut = async () => {
  // eslint-disable-next-line no-restricted-globals -- request would throw for the error status this ignores
  await fetch('/v1/auth/logout', { method: 'POST' });
};

export const listKeys = async () => (await request<ApiKey[] | undefined>('/v1/keys')).data ?? [];

export const createKey = async (key: NewKey) =>
  (await request<CreatedKey>('/v1/keys', { method: 'POST', body: key })).data;

export const revokeKey = async (id: string) => {
  await request(`/v1/keys/${encodeURIComponent(id)}`, { method: 'DELETE' });
};

/** The grants that give roles: the stored ones, oldest first, then the config's. */
export const listGrants = async () => (await request<ListedGrant[] | undefined>('/v1/grants')).data ?? [];

/** Stores a grant, returning it as the server keeps it. */
export const addGrant = async (grant: NewGrant) =>
  (await request<StoredGrant>('/v1/grants', { method: 'POST', body: grant })).data;

export const removeGrant = async (id: string) => {
  await request(`/v1/grants/${encodeURIComponent(id)}`, { method: 'DELETE' });
};

/** A page of the access log, newest first: from the newest entry, or the entries before the entry numbered before. */
export const getAccessLog = async (before?: number) =>
  (await request<AccessLogPage>(`/v1/access${before ? `?before=${before}` : ''}`)).data;

/** Repairs an access log that failed its checks, returning the checkpoint written. */
export const repairAccessLog = async () =>
  (await request<AccessLogEntry>('/v1/access/repair', { method: 'POST' })).data;

/** Confirms the entries a fallback key signed, returning the checkpoint written. */
export const confirmAccessLog = async () =>
  (await request<AccessLogEntry>('/v1/access/checkpoint', { method: 'POST' })).data;
