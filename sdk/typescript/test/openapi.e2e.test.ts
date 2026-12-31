import { afterAll, describe, expect, it } from 'vitest';
import { readEvents, type ServerSentEvent } from '../src/sse.js';
import { maxChamberBytes } from '../src/transport.js';
import { checkExchange, type Exchange, operations, seen } from './contract.js';
import { defined } from './defined.js';

// Checks a real server's responses and stream events against the OpenAPI
// document, sdk/schema/openapi.json, through every operation it describes.
// scripts/e2e.sh runs it twice: against a server without auth
// (REALM_E2E_ADDRESS), and against one with an admin key
// (REALM_E2E_ADMIN_ADDRESS, REALM_E2E_ADMIN_KEY) and a server secret, which
// serves the sign-in, key, grant, and access log routes.
const address = process.env.REALM_E2E_ADDRESS;
const adminAddress = process.env.REALM_E2E_ADMIN_ADDRESS;
const adminKey = process.env.REALM_E2E_ADMIN_KEY;

/** The operations only a server with an auth config serves. */
const needAuth = [
  'listKeys',
  'createKey',
  'revokeKey',
  'listGrants',
  'addGrant',
  'removeGrant',
  'readAccessLog',
  'repairAccessLog',
  'confirmAccessLog',
  'signIn',
  'signInCallback',
  'signOut',
];

const problems: string[] = [];

/**
 * Sends a request and checks the response against the document. A stream's
 * events are read as the SDKs read them, until `until` holds for those read
 * so far, then the stream is closed; it fails if that takes five seconds.
 */
async function send(
  url: string,
  init: RequestInit & { until?: (events: ServerSentEvent[]) => boolean; token?: string } = {},
): Promise<Exchange> {
  const { until, token, ...rest } = init;
  const abort = new AbortController();
  const headers = new Headers(rest.headers);
  if (token) headers.set('Authorization', `Bearer ${token}`);
  const res = await fetch(url, { ...rest, headers, signal: abort.signal, redirect: 'manual' });
  const x: Exchange = { method: rest.method ?? 'GET', url, status: res.status, headers: res.headers, body: '' };
  if (res.headers.get('content-type')?.startsWith('text/event-stream')) {
    const events: ServerSentEvent[] = [];
    await readEvents(
      defined(res.body),
      (event) => {
        events.push(event);
        if (until?.(events)) abort.abort();
      },
      5000,
      maxChamberBytes,
    ).catch((e: unknown) => {
      if (!abort.signal.aborted) throw e;
    });
    expect(until?.(events), `${x.method} ${url}: the stream ended early: ${JSON.stringify(events)}`).toBe(true);
    x.events = events;
  } else {
    x.body = await res.text();
  }
  problems.push(...(await checkExchange(x)));
  return x;
}

/** The data in x's response envelope. */
const dataOf = <T = unknown>(x: Exchange) => (JSON.parse(x.body) as { data: T }).data;

const json = (body: unknown): RequestInit => ({ body: JSON.stringify(body), headers: { 'Content-Type': 'application/json' } });
const sent = (name: string) => (events: ServerSentEvent[]) => events.some((e) => e.event === name);

/** Fails unless every operation in ids has been sent, and its response checked. */
function expectExercised(ids: (id: string) => boolean) {
  const missing = operations.map(({ op }) => op.operationId as string).filter((id) => ids(id) && !seen.has(id));
  expect(missing).toEqual([]);
}

describe.skipIf(!address)('a server without auth answers as its OpenAPI document says', () => {
  const base = `${address}/v1/chambers/contract/`;
  afterAll(() => expectExercised((id) => !needAuth.includes(id)));

  it('serves the contract, its reference, health, and readiness', async () => {
    const doc = await send(`${address}/v1/openapi.json`);
    expect(doc.status).toBe(200);
    expect((await send(`${address}/v1/openapi.json`, { headers: { 'If-None-Match': defined(doc.headers.get('etag')) } })).status).toBe(304);
    expect((await send(`${address}/v1/realm.schema.json`)).status).toBe(200);
    const docs = await send(`${address}/v1/docs`);
    expect(docs.status).toBe(200);
    expect((await send(`${address}/v1/docs`, { headers: { 'If-None-Match': defined(docs.headers.get('etag')) } })).status).toBe(304);
    expect((await send(`${address}/healthz`)).status).toBe(200);
    expect((await send(`${address}/readyz`)).status).toBe(200);
    // every API response points to the document
    expect(doc.headers.get('link')).toBe('</v1/openapi.json>; rel="describedby"');
  });

  it('reads and writes chambers', async () => {
    const flag = { type: 'boolean', value: false, targeting: [{ id: 'vip', clauses: [{ attribute: 'key', op: 'in', values: ['vip'] }], value: true }] };
    expect((await send(base, { method: 'POST', ...json({ rules: { beta: flag } }) })).status).toBe(201);
    expect((await send(`${base}child/`, { method: 'POST', ...json({ rules: { msg: { type: 'string', value: 'hi' } } }) })).status).toBe(201);
    expect((await send(base, { method: 'POST', ...json({ rulez: {} }) })).status).toBe(400);
    expect((await send(base, { method: 'POST', ...json({ rules: {} }), headers: { 'If-None-Match': '*' } })).status).toBe(412);

    expect((await send(`${base}child/`)).status).toBe(200);
    const own = await send(`${base}child/?inherit=false`);
    expect(own.headers.get('etag')).toBeTruthy();
    expect((await send(`${base}child/?inherit=layers`)).status).toBe(200);
    expect((await send(`${base}?subtree=true`)).status).toBe(200);
    expect((await send(`${base}?list=true`)).status).toBe(200);
    expect((await send(base, { method: 'LIST' })).status).toBe(200);
    expect((await send(`${base}none/`)).status).toBe(404);
    expect((await send(`${base}?subtree=maybe`)).status).toBe(400);

    // without auth, any caller may name the user it acts for
    const patched = await send(`${base}child/`, {
      method: 'PATCH',
      ...json({ rules: { more: { type: 'number', value: 1 } } }),
      headers: { 'If-Match': defined(own.headers.get('etag')), 'Content-Type': 'application/json', 'X-Realm-On-Behalf-Of': 'manager@tenant.example' },
    });
    expect(patched.status).toBe(204);
    expect((await send(`${base}none/`, { method: 'PATCH', ...json({ rules: {} }) })).status).toBe(400);
  });

  it('streams chambers and subtrees', async () => {
    const chamber = await send(`${base}child/?watch=true`, { until: sent('chamber') });
    expect(chamber.status).toBe(200);

    expect((await send(`${base}gone/`, { method: 'POST', ...json({ rules: {} }) })).status).toBe(201);
    let deletion: Promise<Exchange> | undefined;
    const { events } = await send(`${base}?subtree=true&watch=true`, {
      until: (events) => {
        // once the snapshot is sent, a deletion follows it
        if (sent('synced')(events)) deletion ??= send(`${base}gone/`, { method: 'DELETE' });
        return sent('deleted')(events);
      },
    });
    expect((await deletion)?.status).toBe(204);
    expect(defined(events).map((e) => e.event)).toContain('synced');
  });

  it('resumes subtree streams', async () => {
    const watch = `${base}?subtree=true&watch=true`;
    /** What a stream's first synced event says. */
    const synced = (x: Exchange) => JSON.parse(defined(defined(x.events).find((e) => e.event === 'synced')).data) as { chambers: number; resumed?: boolean };
    // a position no server gave is no error: it gets everything
    const everything = synced(await send(`${watch}&since=none`, { until: sent('synced') }));
    expect(everything).toMatchObject({ chambers: expect.any(Number) as number });
    expect(everything.resumed).toBeUndefined();

    const read = await send(`${base}?subtree=true`);
    const position = read.headers.get('x-realm-position');
    if (position === null) return; // storage without a history, such as a --dev server's
    let change: Promise<Exchange> | undefined;
    const resumed = await send(`${watch}&since=${encodeURIComponent(position)}`, {
      until: (events) => {
        if (sent('synced')(events)) change ??= send(`${base}later/`, { method: 'POST', ...json({ rules: {} }) });
        return sent('position')(events);
      },
    });
    expect((await change)?.status).toBe(201);
    // before synced, it may repeat a change the server heard of after the read
    const names = defined(resumed.events).map((e) => e.event);
    expect(names.slice(names.indexOf('synced'))).toEqual(['synced', 'chamber', 'position']);
    expect(synced(resumed)).toMatchObject({ chambers: everything.chambers, resumed: true });
  });

  it('evaluates flags, and streams them', async () => {
    const evaluate = `${address}/v1/evaluate/contract/child/`;
    expect((await send(evaluate, { method: 'POST', ...json({ key: 'vip', attributes: { tier: '3' } }) })).status).toBe(200);
    expect((await send(evaluate, { method: 'POST' })).status).toBe(200);
    expect((await send(evaluate, { method: 'POST', ...json({ key: 1 }) })).status).toBe(400);
    expect((await send(`${address}/v1/evaluate/contract/none/`, { method: 'POST' })).status).toBe(404);
    const stream = await send(`${evaluate}?watch=true`, { method: 'POST', ...json({ key: 'vip' }), until: sent('flags') });
    expect(stream.status).toBe(200);
  });

  it('serves history', async () => {
    const history = `${address}/v1/history/contract/child/`;
    const list = await send(history);
    expect(list.status).toBe(200);
    const latest = defined(dataOf<{ revision: number; onBehalfOf?: string }[]>(list)[0]);
    expect(latest.onBehalfOf).toBe('manager@tenant.example');
    expect((await send(`${history}?revision=${latest.revision}`)).status).toBe(200);
    expect((await send(`${history}?revision=0`)).status).toBe(400);
    expect((await send(`${history}?revision=999999`)).status).toBe(404);
  });

  it('serves the catalog', async () => {
    const attribute = `${address}/v1/catalog/contract-tenant`;
    expect((await send(attribute, { method: 'PUT', ...json({ values: { t1: 'Tenant one' } }) })).status).toBe(204);
    expect((await send(attribute, { method: 'POST', ...json({ values: { t1: 'Tenant 1' } }) })).status).toBe(204);
    expect((await send(attribute, { method: 'PATCH', ...json({ values: { t2: 'Tenant 2', t1: null } }) })).status).toBe(200);
    expect((await send(attribute)).status).toBe(200);
    expect((await send(`${address}/v1/catalog`)).status).toBe(200);
    expect((await send(attribute, { method: 'DELETE' })).status).toBe(204);
    expect((await send(attribute)).status).toBe(404);
  });

  it('describes the caller, and deletes chambers', async () => {
    expect((await send(`${address}/v1/auth/me`)).status).toBe(200);
    expect((await send(`${base}child/`, { method: 'DELETE' })).status).toBe(204);
    expect((await send(`${base}child/`, { method: 'DELETE' })).status).toBe(404);
    expect((await send(`${base}?recursive=true`, { method: 'DELETE' })).status).toBe(200);
  });

  it('every response and event matches the document', () => {
    expect(problems).toEqual([]);
  });
});

describe.skipIf(!adminAddress || !adminKey)('a server with auth answers as its OpenAPI document says', () => {
  afterAll(() => expectExercised((id) => needAuth.includes(id)));

  it('refuses requests without credentials, or with the wrong ones', async () => {
    expect((await send(`${adminAddress}/v1/chambers/`)).status).toBe(401);
    expect((await send(`${adminAddress}/v1/keys`, { token: `${adminKey}x` })).status).toBe(401);
    expect((await send(`${adminAddress}/v1/auth/me`)).status).toBe(200);
  });

  it('manages keys', async () => {
    expect((await send(`${adminAddress}/v1/keys`, { token: adminKey })).status).toBe(200);
    const created = await send(`${adminAddress}/v1/keys`, { method: 'POST', token: adminKey, ...json({ name: 'contract', access: 'read', path: '/contract/' }) });
    expect(created.status).toBe(201);
    const { key, token } = dataOf<{ key: { id: string }; token: string }>(created);
    expect((await send(`${adminAddress}/v1/keys`, { token })).status).toBe(403);
    expect((await send(`${adminAddress}/v1/keys`, { method: 'POST', token: adminKey, ...json({ name: '', access: 'read' }) })).status).toBe(400);

    // a key with the catalog capability labels values without reading the catalog
    const labeler = await send(`${adminAddress}/v1/keys`, {
      method: 'POST',
      token: adminKey,
      ...json({ name: 'onboarding', access: 'write', path: '/contract/', catalog: true }),
    });
    expect(labeler.status).toBe(201);
    const { key: labelKey, token: labelToken } = dataOf<{ key: { id: string; catalog?: boolean }; token: string }>(labeler);
    expect(labelKey.catalog).toBe(true);
    expect((await send(`${adminAddress}/v1/auth/me`, { token: labelToken })).status).toBe(200);
    const attribute = `${adminAddress}/v1/catalog/contract-location`;
    const labeled = await send(attribute, { method: 'PATCH', token: labelToken, ...json({ values: { l1: 'Location 1' } }) });
    expect(labeled.status).toBe(200);
    expect(dataOf(labeled)).toEqual({ values: { l1: 'Location 1' } });
    expect((await send(attribute, { token: labelToken })).status).toBe(403);
    expect((await send(attribute, { method: 'DELETE', token: adminKey })).status).toBe(204);

    // a key scoped beneath the root reads the lineage of its chambers, parents included
    const child = `${adminAddress}/v1/chambers/contract/child/`;
    expect((await send(child, { method: 'POST', token: labelToken, ...json({ rules: {} }) })).status).toBe(201);
    expect((await send(`${child}?inherit=layers`, { token })).status).toBe(200);
    expect((await send(`${adminAddress}/v1/chambers/contract/?recursive=true`, { method: 'DELETE', token: labelToken })).status).toBe(200);

    for (const id of [key.id, labelKey.id]) {
      expect((await send(`${adminAddress}/v1/keys/${id}`, { method: 'DELETE', token: adminKey })).status).toBe(204);
    }
    expect((await send(`${adminAddress}/v1/keys/${key.id}`, { method: 'DELETE', token: adminKey })).status).toBe(404);
  });

  it('records the user a delegate key names', async () => {
    const created = await send(`${adminAddress}/v1/keys`, {
      method: 'POST',
      token: adminKey,
      ...json({ name: 'contract-delegate', access: 'write', path: '/contract-delegate/', delegate: true }),
    });
    expect(created.status).toBe(201);
    const { key, token } = dataOf<{ key: { id: string; delegate?: boolean }; token: string }>(created);
    expect(key.delegate).toBe(true);
    expect((await send(`${adminAddress}/v1/keys`, { token: adminKey })).status).toBe(200);
    expect(dataOf<{ user: { delegate?: boolean } }>(await send(`${adminAddress}/v1/auth/me`, { token })).user.delegate).toBe(true);

    const chamber = `${adminAddress}/v1/chambers/contract-delegate/`;
    const body = JSON.stringify({ rules: { beta: { type: 'boolean', value: true } } });
    const naming = (user: string) => ({ 'Content-Type': 'application/json', 'X-Realm-On-Behalf-Of': user });
    expect((await send(chamber, { method: 'POST', token, body, headers: naming('manager@tenant.example') })).status).toBe(201);
    expect((await send(chamber, { method: 'PATCH', token, body, headers: naming(' ') })).status).toBe(400);
    expect((await send(chamber, { method: 'PATCH', token: adminKey, body, headers: naming('manager@tenant.example') })).status).toBe(403);

    const history = `${adminAddress}/v1/history/contract-delegate/`;
    const [latest] = dataOf<{ revision: number; actor: string; onBehalfOf?: string }[]>(await send(history, { token }));
    expect(latest).toMatchObject({ actor: `key:contract-delegate (${key.id})`, onBehalfOf: 'manager@tenant.example' });
    const one = dataOf<{ onBehalfOf?: string }>(await send(`${history}?revision=${defined(latest).revision}`, { token }));
    expect(one.onBehalfOf).toBe('manager@tenant.example');

    expect((await send(chamber, { method: 'DELETE', token, headers: naming('manager@tenant.example') })).status).toBe(204);
    expect((await send(`${adminAddress}/v1/keys/${key.id}`, { method: 'DELETE', token: adminKey })).status).toBe(204);
  });

  it('serves the access log', async () => {
    const created = await send(`${adminAddress}/v1/keys`, { method: 'POST', token: adminKey, ...json({ name: 'contract-log', access: 'read' }) });
    expect(created.status).toBe(201);
    const { key, token } = dataOf<{ key: { id: string }; token: string }>(created);
    expect((await send(`${adminAddress}/v1/keys/${key.id}`, { method: 'DELETE', token: adminKey })).status).toBe(204);

    const log = await send(`${adminAddress}/v1/access?limit=2`, { token: adminKey });
    expect(log.status).toBe(200);
    const page = dataOf<{ entries: { seq: number; kind: string; signedBy?: string }[]; signingKey: string }>(log);
    expect(page.signingKey).toMatch(/^[0-9a-f]{16}$/);
    expect(page.entries.map((e) => e.kind)).toEqual(['keyRevoked', 'keyCreated']);
    expect(page.entries.every((e) => e.signedBy === page.signingKey)).toBe(true);
    expect((await send(`${adminAddress}/v1/access?before=${defined(page.entries[1]).seq}`, { token: adminKey })).status).toBe(200);
    expect((await send(`${adminAddress}/v1/access?limit=some`, { token: adminKey })).status).toBe(400);
    expect((await send(`${adminAddress}/v1/access`, { token })).status).toBe(401);

    // a log that passes its checks has nothing to repair, and one no
    // fallback key signed nothing to confirm
    expect((await send(`${adminAddress}/v1/access/repair`, { method: 'POST', token: adminKey })).status).toBe(409);
    expect((await send(`${adminAddress}/v1/access/checkpoint`, { method: 'POST', token: adminKey })).status).toBe(409);
    expect((await send(`${adminAddress}/v1/access/checkpoint`, { method: 'POST', token })).status).toBe(401);
  });

  it('manages stored grants', async () => {
    const added = await send(`${adminAddress}/v1/grants`, { method: 'POST', token: adminKey, ...json({ role: 'editor', emails: ['dev@example.com'], paths: ['/contract/'] }) });
    expect(added.status).toBe(201);
    const { id } = dataOf<{ id: string }>(added);
    const list = await send(`${adminAddress}/v1/grants`, { token: adminKey });
    expect(list.status).toBe(200);
    expect(dataOf<{ id?: string }[]>(list).map((g) => g.id)).toContain(id);
    expect((await send(`${adminAddress}/v1/grants`, { method: 'POST', token: adminKey, ...json({ role: 'admin', emails: ['dev@example.com'] }) })).status).toBe(400);
    expect((await send(`${adminAddress}/v1/grants/${id}`, { method: 'DELETE', token: adminKey })).status).toBe(204);
    expect((await send(`${adminAddress}/v1/grants/${id}`, { method: 'DELETE', token: adminKey })).status).toBe(404);

    // each change is an entry of the access log
    const log = await send(`${adminAddress}/v1/access?limit=2`, { token: adminKey });
    expect(dataOf<{ entries: { kind: string }[] }>(log).entries.map((e) => e.kind)).toEqual(['grantRemoved', 'grantAdded']);
  });

  it('serves the sign-in routes', async () => {
    // the server has no providers: sign-in reaches its routes, which know none
    expect((await send(`${adminAddress}/v1/auth/login/none`)).status).toBe(404);
    expect((await send(`${adminAddress}/v1/auth/callback/none?code=c&state=s`)).status).toBe(404);
    expect((await send(`${adminAddress}/v1/auth/logout`, { method: 'POST' })).status).toBe(204);
  });

  it('every response matches the document', () => {
    expect(problems).toEqual([]);
  });
});
