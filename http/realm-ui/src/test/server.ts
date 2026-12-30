// A fake realm server for component tests: it answers the requests the UI
// sends (see api.ts) from chambers, history, keys, grants, a catalog, and an
// access log held in memory, as realm's API does (sdk/schema/openapi.json), and records each
// request. A test seeds what it needs, and answers a request differently
// with on().
import { vi } from 'vitest';
import type {
  AccessLogEntry,
  AccessLogPage,
  AccessLogProblem,
  ApiKey,
  Catalog,
  CreatedKey,
  Flag,
  Layer,
  Lineage,
  ListedGrant,
  Me,
  NewGrant,
  NewKey,
  Principal,
  Revision,
  StoredGrant,
  WireChamber,
} from '../models/response.ts';
import { defined } from './defined.ts';

/** A request the UI sent. */
export type Call = {
  method: string;
  /** The URL as sent. */
  url: string;
  /** The URL's path, decoded segment by segment, as realm reads it. */
  path: string;
  query: URLSearchParams;
  headers: Record<string, string>;
  /** The JSON body, parsed. */
  body?: unknown;
};

/** Answers a request in place of the fake, or returns undefined to leave it to the fake. */
export type Handler = (call: Call) => Response | undefined;

/** A response in realm's envelope. */
export const reply = (status: number, data?: unknown, headers: Record<string, string> = {}) =>
  data === undefined
    ? new Response(null, { status, headers })
    : new Response(JSON.stringify({ data }), { status, headers: { 'Content-Type': 'application/json', ...headers } });

/** A failure, with the message realm sends. */
export const failure = (status: number, message: string) =>
  new Response(JSON.stringify({ errors: [message] }), { status, headers: { 'Content-Type': 'application/json' } });

/** Who calls a server without sign-in: anyone may do anything. */
export const anonymous: Me = { authEnabled: false, user: null, canEdit: true, isAdmin: true, providers: [] };

/** A signed-in user, with role on every chamber and the higher roles of paths. */
export const signedIn = (user: Partial<Principal> & Pick<Principal, 'role'>): Me => ({
  authEnabled: true,
  user: { kind: 'user', id: 'sam@example.com', name: 'Sam', provider: 'example', ...user },
  canEdit: user.role === 'editor' || user.role === 'admin',
  isAdmin: user.role === 'admin',
  providers: [{ name: 'example', displayName: 'Example', type: 'oidc' }],
});

const ensureSlash = (p: string) => (p.endsWith('/') ? p : p + '/');

/** The chambers a path's lineage consults: the path, then each ancestor up to the root, nearest first. */
const lineagePaths = (path: string) => {
  const paths = [path];
  for (let p = path; p !== '/';) {
    p = p.slice(0, p.lastIndexOf('/', p.length - 2) + 1);
    paths.push(p);
  }
  return paths;
};

export class FakeRealm {
  /** The chambers stored, by canonical path (with a trailing slash). */
  readonly chambers = new Map<string, WireChamber>();
  /** Each path's revisions, oldest first. */
  readonly history = new Map<string, Revision[]>();
  me: Me = anonymous;
  keys: ApiKey[] = [];
  /** The grants stored in the access log, oldest first. */
  storedGrants: StoredGrant[] = [];
  /** The config's grants, as GET /v1/grants lists them. */
  configGrants: ListedGrant[] = [];
  catalog: Catalog = {};
  /** The access log, oldest first, as a server with sign-in keeps it. */
  accessLog: AccessLogEntry[] = [];
  /** The fingerprint of the key the server signs the access log with. */
  signingKey = '0123456789abcdef';
  /** The fingerprints of the fallback keys: the entries they signed since the newest checkpoint await confirmation. */
  fallbackSigningKeys: string[] = [];
  /** Why the access log failed its checks, if it did: admins see it in /v1/auth/me. */
  accessLogProblem?: AccessLogProblem;
  /** Every request, in the order sent. */
  readonly calls: Call[] = [];

  private readonly versions = new Map<string, number>();
  private readonly handlers: Handler[] = [];
  private revision = 0;

  /** Stores chambers by path, as if someone saved them; each gets a revision. */
  seed(chambers: Record<string, WireChamber>) {
    for (const [path, chamber] of Object.entries(chambers)) {
      this.store(ensureSlash(path), chamber, 'seed@example.com');
    }
    return this;
  }

  /** The ETag the chamber at path is served with now. */
  etagOf(path: string) {
    const version = this.versions.get(ensureSlash(path));
    return version === undefined ? null : `"${version}"`;
  }

  /** Answers requests with handler before the fake does; the latest handler is asked first. */
  on(handler: Handler) {
    this.handlers.unshift(handler);
    return this;
  }

  /** The requests sent with method to the route of path (such as /v1/chambers/prod/). */
  sent(method: string, path: string) {
    return this.calls.filter((c) => c.method === method && c.path === path);
  }

  /** Serves this fake as the page's fetch until the test ends. */
  install() {
    vi.stubGlobal('fetch', this.fetch);
    return this;
  }

  // a request it cannot read rejects, as a browser's fetch does, rather than throwing
  readonly fetch = (input: string | URL | Request, init: RequestInit = {}): Promise<Response> => {
    try {
      return Promise.resolve(this.respond(input, init));
    } catch (err) {
      return Promise.reject(err instanceof Error ? err : new Error(String(err)));
    }
  };

  private respond(input: string | URL | Request, init: RequestInit): Response {
    const href = typeof input === 'string' ? input : input instanceof URL ? input.href : input.url;
    const url = new URL(href, 'http://realm.test');
    const call: Call = {
      method: init.method ?? 'GET',
      url: href,
      path: url.pathname.split('/').map(decodeURIComponent).join('/'),
      query: url.searchParams,
      headers: Object.fromEntries(new Headers(init.headers).entries()),
      body: typeof init.body === 'string' ? JSON.parse(init.body) : undefined,
    };
    this.calls.push(call);
    for (const handler of this.handlers) {
      const answer = handler(call);
      if (answer) return answer;
    }
    return this.answer(call);
  }

  private answer(call: Call): Response {
    const { method, path } = call;
    const route = (prefix: string) => (path.startsWith(prefix) ? ensureSlash(path.slice(prefix.length - 1)) : null);
    const chamber = route('/v1/chambers/');
    if (chamber !== null) {
      return method === 'POST' ? this.write(chamber, call) : this.read(chamber, call.query);
    }
    const history = route('/v1/history/');
    if (history !== null && method === 'GET') {
      return this.readHistory(history, call.query);
    }
    if (path === '/v1/auth/me' && method === 'GET') {
      const problem = this.me.authEnabled && this.me.isAdmin ? this.accessLogProblem : undefined;
      return reply(200, problem ? { ...this.me, accessLogProblem: problem } : this.me);
    }
    // the access log and stored grants are kept only with sign-in, and only admins read them
    if (['/v1/access', '/v1/grants'].some((route) => path === route || path.startsWith(route + '/'))) {
      if (!this.me.authEnabled) return failure(404, 'not found');
      if (!this.me.isAdmin) return failure(403, 'only administrators may do this');
    }
    if (path === '/v1/access' || path.startsWith('/v1/access/')) {
      if (path === '/v1/access' && method === 'GET') return this.readAccessLog(call.query);
      if (path === '/v1/access/repair' && method === 'POST') return this.repairAccessLog();
      if (path === '/v1/access/checkpoint' && method === 'POST') return this.confirmAccessLog();
    }
    if (path === '/v1/grants' || path.startsWith('/v1/grants/')) {
      if (path === '/v1/grants' && method === 'GET') {
        const stored = this.storedGrants.map((g): ListedGrant => ({ source: 'stored', ...g }));
        return reply(200, [...stored, ...this.configGrants]);
      }
      if (method === 'POST' || method === 'DELETE') {
        const id = path.slice('/v1/grants/'.length);
        if ((method === 'POST') !== (path === '/v1/grants')) return failure(405, 'method not allowed');
        const refused = this.refusesChanges();
        if (refused) return refused;
        return method === 'POST' ? this.addGrant(call.body as NewGrant) : this.removeGrant(id);
      }
    }
    if (path === '/v1/auth/logout' && method === 'POST') {
      this.me = { ...this.me, user: null };
      return reply(204);
    }
    if (path === '/v1/catalog' && method === 'GET') return reply(200, this.catalog);
    if (path === '/v1/keys' && method === 'GET') return reply(200, this.keys);
    if (path === '/v1/keys' && method === 'POST') return this.createKey(call.body as NewKey);
    if (path.startsWith('/v1/keys/') && method === 'DELETE') {
      const refused = this.refusesChanges();
      if (refused) return refused;
      const id = path.slice('/v1/keys/'.length);
      const revoked = this.keys.find((k) => k.id === id);
      if (!revoked) return failure(404, `no key ${id}`);
      this.keys = this.keys.filter((k) => k.id !== id);
      this.logged({ kind: 'keyRevoked', key: revoked });
      return reply(204);
    }
    return failure(404, `the fake realm does not serve ${method} ${path}`);
  }

  private read(path: string, query: URLSearchParams): Response {
    if (query.get('list') === 'true') {
      const names = new Set<string>();
      for (const stored of this.chambers.keys()) {
        if (stored === path) names.add('.');
        else if (stored.startsWith(path)) names.add(stored.slice(path.length).split('/')[0] + '/');
      }
      return names.size === 0 ? failure(404, 'not found') : reply(200, [...names].sort());
    }
    const own = this.chambers.get(path);
    if (own === undefined) return failure(404, 'not found');
    const etag = { ETag: defined(this.etagOf(path)) };
    if (query.get('inherit') === 'false') return reply(200, own, etag);
    if (query.get('inherit') === 'layers') return reply(200, this.lineage(path), etag);
    return failure(400, 'the fake realm serves chambers with inherit=false or inherit=layers only');
  }

  /** The lineage of path, resolved as Lineage.Resolve does (pkg/storage/lineage.go). */
  private lineage(path: string): Lineage {
    const layers: Layer[] = lineagePaths(path).map((p) => {
      const chamber = this.chambers.get(p);
      if (!chamber) return { path: p, status: 'missing' };
      // as stored: a flag written as null is served as null, and hides its parents' definitions
      const rules = chamber.rules as Layer['rules'];
      return Object.keys(rules ?? {}).length > 0 ? { path: p, status: 'ok', rules } : { path: p, status: 'ok' };
    });
    // a flag an ancestor seals comes from the farthest ancestor that seals it
    const sealedAt = new Map<string, number>();
    layers.forEach((layer, i) => {
      if (i === 0) return;
      for (const [key, flag] of Object.entries(layer.rules ?? {}))
        if ((flag as Flag | null)?.sealed) sealedAt.set(key, i);
    });
    const sources: Record<string, string> = {};
    const hidden: Record<string, string[]> = {};
    layers.forEach((layer, i) => {
      for (const key of Object.keys(layer.rules ?? {})) {
        const s = sealedAt.get(key);
        if (s !== undefined && i < s) (hidden[key] ??= []).push(layer.path);
        else if (!(key in sources)) sources[key] = layer.path;
      }
    });
    const sealedBy = Object.fromEntries([...sealedAt].map(([key, i]) => [key, layers[i].path]));
    return {
      inheritable: true,
      layers,
      sources,
      ...(sealedAt.size > 0 ? { sealedBy } : {}),
      ...(Object.keys(hidden).length > 0 ? { hidden } : {}),
    };
  }

  private write(path: string, call: Call): Response {
    const current = this.etagOf(path);
    const ifMatch = call.headers['if-match'];
    const ifNoneMatch = call.headers['if-none-match'];
    if ((ifNoneMatch === '*' && current !== null) || (ifMatch !== undefined && ifMatch !== current)) {
      return failure(412, 'precondition failed');
    }
    const actor = call.headers['x-realm-actor'] || this.me.user?.id || 'anonymous';
    return reply(201, undefined, { ETag: this.store(path, call.body as WireChamber, actor) });
  }

  /** Saves chamber at path with a revision in its history, returning its new ETag. */
  private store(path: string, chamber: WireChamber, actor: string) {
    const revision = ++this.revision;
    const etag = `"${revision}"`;
    this.chambers.set(path, structuredClone(chamber));
    this.versions.set(path, revision);
    const revisions = this.history.get(path) ?? [];
    revisions.push({
      revision,
      time: new Date(Date.UTC(2026, 0, 1, 0, revision)).toISOString(),
      actor,
      operation: 'put',
      etag,
      chamber: structuredClone(chamber) as Revision['chamber'],
    });
    this.history.set(path, revisions);
    return etag;
  }

  private readHistory(path: string, query: URLSearchParams): Response {
    const revisions = this.history.get(path) ?? [];
    const wanted = query.get('revision');
    if (wanted !== null) {
      const rev = revisions.find((r) => r.revision === Number(wanted));
      return rev ? reply(200, rev) : failure(404, `no revision ${wanted}`);
    }
    // newest first, without their chambers
    return reply(
      200,
      [...revisions].reverse().map((rev) => {
        const listed = { ...rev };
        delete listed.chamber;
        return listed;
      })
    );
  }

  /** Whether the server ignores the entry seq, as GET /v1/access marks it. */
  private ignored(entry: AccessLogEntry) {
    const p = this.accessLogProblem;
    return (
      entry.kind === 'missing' ||
      entry.kind === 'unreadable' ||
      (p !== undefined && p.reason !== 'rollback' && entry.seq >= p.seq)
    );
  }

  /** Appends an entry the signed-in user made to the access log, and returns it. */
  private logged(entry: Omit<AccessLogEntry, 'seq' | 'time' | 'actor'>) {
    const logged: AccessLogEntry = {
      seq: this.newestSeq() + 1,
      time: '2026-01-02T00:00:00Z',
      actor: this.me.user?.id ?? 'anonymous',
      signedBy: this.signingKey,
      ...entry,
    };
    this.accessLog = [...this.accessLog, logged];
    return logged;
  }

  /** The refusal of an access change while the log fails its checks, as the server's AccessLog.change refuses it. */
  private refusesChanges(): Response | undefined {
    const problem = this.accessLogProblem;
    return problem && failure(409, `access changes are refused: ${problem.message}`);
  }

  private newestSeq() {
    return this.accessLog.length > 0 ? this.accessLog[this.accessLog.length - 1].seq : 0;
  }

  private readAccessLog(query: URLSearchParams): Response {
    const limit = Math.min(Number(query.get('limit') || 50), 200);
    const before = Number(query.get('before') || 0);
    const newest = this.newestSeq();
    const checkpoint = this.newestCheckpoint();
    const entries = [...this.accessLog]
      .reverse()
      .filter((e) => before === 0 || e.seq < before)
      .slice(0, limit)
      .map((e) =>
        this.ignored(e) ? { ...e, ignored: true } : this.unconfirmed(e, checkpoint) ? { ...e, unconfirmed: true } : e
      );
    const page: AccessLogPage = {
      entries,
      newest: { seq: newest, hash: `hash-${newest}` },
      signingKey: this.signingKey,
      ...(this.awaitingConfirmation() ? { awaitingConfirmation: true } : {}),
      ...(this.accessLogProblem ? { problem: this.accessLogProblem } : {}),
    };
    return reply(200, page);
  }

  /** Whether a fallback key signed the entry, at or after the newest checkpoint, as GET /v1/access marks it. */
  private unconfirmed(entry: AccessLogEntry, checkpoint: number) {
    return (
      entry.seq >= checkpoint &&
      !this.ignored(entry) &&
      entry.signedBy !== undefined &&
      this.fallbackSigningKeys.includes(entry.signedBy)
    );
  }

  /** The newest checkpoint's number; 0 without one. */
  private newestCheckpoint() {
    return this.accessLog.reduce((seq, e) => (e.kind === 'checkpoint' ? e.seq : seq), 0);
  }

  /** Whether entries a fallback key signed since the newest checkpoint wait for confirmation. */
  private awaitingConfirmation() {
    const checkpoint = this.newestCheckpoint();
    return this.accessLog.some((e) => this.unconfirmed(e, checkpoint));
  }

  private confirmAccessLog(): Response {
    const refused = this.refusesChanges();
    if (refused) return refused;
    if (!this.awaitingConfirmation()) {
      return failure(
        409,
        'the access log has nothing to confirm: no entry since the newest checkpoint was signed by a fallback key'
      );
    }
    return reply(200, this.logged({ kind: 'checkpoint', reason: 'rotated', state: { keys: {} } }));
  }

  private repairAccessLog(): Response {
    const problem = this.accessLogProblem;
    if (!problem) return failure(409, 'the access log passes its checks: there is nothing to repair');
    if (problem.reason === 'rollback') return failure(409, 'a rollback cannot be repaired: restart every server');
    const repair = this.logged({
      kind: 'checkpoint',
      reason: 'repaired',
      state: { keys: {} },
      discarded: this.accessLog.filter((e) => e.seq >= problem.seq).map((e) => e.seq),
    });
    this.accessLogProblem = undefined;
    return reply(200, repair);
  }

  private addGrant(req: NewGrant): Response {
    if (req.role !== 'editor' && req.role !== 'viewer') {
      return failure(400, 'invalid grant: role must be "editor" or "viewer"');
    }
    const named = [req.emails, req.domains, req.githubOrgs, req.groups].some((values) => values?.length);
    if (!named)
      return failure(400, 'invalid grant: the grant names nobody: list emails, domains, githubOrgs, or groups');
    const grant: StoredGrant = {
      ...req,
      ...(req.paths ? { paths: req.paths.map(ensureSlash) } : {}),
      id: `g${this.storedGrants.length + 1}`,
      createdAt: '2026-01-02T00:00:00Z',
      createdBy: this.me.user?.id ?? 'anonymous',
    };
    this.storedGrants = [...this.storedGrants, grant];
    this.logged({ kind: 'grantAdded', grant });
    return reply(201, grant);
  }

  private removeGrant(id: string): Response {
    const removed = this.storedGrants.find((g) => g.id === id);
    if (!removed) return failure(404, `no grant ${id}`);
    this.storedGrants = this.storedGrants.filter((g) => g !== removed);
    this.logged({ kind: 'grantRemoved', grant: removed });
    return reply(204);
  }

  private createKey(key: NewKey): Response {
    const refused = this.refusesChanges();
    if (refused) return refused;
    const created: ApiKey = {
      id: `k${this.keys.length + 1}`,
      name: key.name,
      access: key.access,
      path: ensureSlash(key.path || '/'),
      ...(key.catalog ? { catalog: true } : {}),
      ...(key.delegate ? { delegate: true } : {}),
      ...(key.attributes && Object.keys(key.attributes).length > 0 ? { attributes: key.attributes } : {}),
      createdAt: '2026-01-01T00:00:00Z',
      createdBy: this.me.user?.id ?? 'anonymous',
    };
    this.keys = [...this.keys, created];
    this.logged({ kind: 'keyCreated', key: created });
    return reply(201, { key: created, token: `realm_${created.id}_secret` } satisfies CreatedKey);
  }
}
