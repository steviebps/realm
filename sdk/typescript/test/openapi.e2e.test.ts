import { afterAll, describe, expect, it } from 'vitest';
import { checkExchange, operations, seen } from './contract.js';

// Checks a real server's responses and stream events against the OpenAPI
// document, sdk/schema/openapi.json, through every operation it describes.
// scripts/e2e.sh runs it twice: against a server without auth
// (REALM_E2E_ADDRESS), and against one with an admin key
// (REALM_E2E_ADMIN_ADDRESS, REALM_E2E_ADMIN_KEY), which serves the sign-in
// and key routes.
const address = process.env.REALM_E2E_ADDRESS;
const adminAddress = process.env.REALM_E2E_ADMIN_ADDRESS;
const adminKey = process.env.REALM_E2E_ADMIN_KEY;

/** The operations only a server with an auth config serves. */
const needAuth = ['listKeys', 'createKey', 'revokeKey', 'signIn', 'signInCallback', 'signOut'];

const problems: string[] = [];

interface Sent {
  status: number;
  headers: Headers;
  body: string;
}

/**
 * Sends a request and checks the response against the document. A stream is
 * read until `until` holds for the text read so far (or five seconds pass),
 * then closed.
 */
async function send(
  url: string,
  init: RequestInit & { until?: (text: string) => boolean; token?: string } = {},
): Promise<Sent> {
  const { until, token, ...rest } = init;
  const abort = new AbortController();
  const headers = new Headers(rest.headers);
  if (token) headers.set('Authorization', `Bearer ${token}`);
  const res = await fetch(url, { ...rest, headers, signal: abort.signal, redirect: 'manual' });
  let body = '';
  if (res.headers.get('content-type')?.startsWith('text/event-stream')) {
    const reader = res.body!.getReader();
    const decoder = new TextDecoder();
    const deadline = setTimeout(() => abort.abort(), 5000);
    try {
      while (!until?.(body)) {
        const { done, value } = await reader.read();
        if (done) break;
        body += decoder.decode(value, { stream: true });
      }
    } catch (e) {
      if (!abort.signal.aborted) throw e;
    } finally {
      clearTimeout(deadline);
      abort.abort();
    }
    expect(until?.(body), `${rest.method ?? 'GET'} ${url}: the stream ended early: ${body}`).toBe(true);
  } else {
    body = await res.text();
  }
  problems.push(...(await checkExchange({ method: rest.method ?? 'GET', url, status: res.status, headers: res.headers, body })));
  return { status: res.status, headers: res.headers, body };
}

const json = (body: unknown): RequestInit => ({ body: JSON.stringify(body), headers: { 'Content-Type': 'application/json' } });
const events = (name: string, n = 1) => (text: string) => text.split(`event: ${name}\n`).length > n;

/** Fails unless every operation in ids has been sent, and its response checked. */
function expectExercised(ids: (id: string) => boolean) {
  const missing = operations()
    .filter(({ op }) => ids(op.operationId as string))
    .filter(({ method, template }) => ![...seen].some((s) => s.startsWith(`${method} ${template} `)))
    .map(({ op }) => op.operationId);
  expect(missing).toEqual([]);
}

describe.skipIf(!address)('a server without auth answers as its OpenAPI document says', () => {
  const base = `${address}/v1/chambers/contract/`;
  afterAll(() => expectExercised((id) => !needAuth.includes(id)));

  it('serves the contract, health, and readiness', async () => {
    const doc = await send(`${address}/v1/openapi.json`);
    expect(doc.status).toBe(200);
    expect((await send(`${address}/v1/openapi.json`, { headers: { 'If-None-Match': doc.headers.get('etag')! } })).status).toBe(304);
    expect((await send(`${address}/v1/realm.schema.json`)).status).toBe(200);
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

    const patched = await send(`${base}child/`, {
      method: 'PATCH',
      ...json({ rules: { more: { type: 'number', value: 1 } } }),
      headers: { 'If-Match': own.headers.get('etag')!, 'Content-Type': 'application/json' },
    });
    expect(patched.status).toBe(204);
    expect((await send(`${base}none/`, { method: 'PATCH', ...json({ rules: {} }) })).status).toBe(400);
  });

  it('streams chambers and subtrees', async () => {
    const chamber = await send(`${base}child/?watch=true`, { until: events('chamber') });
    expect(chamber.status).toBe(200);

    expect((await send(`${base}gone/`, { method: 'POST', ...json({ rules: {} }) })).status).toBe(201);
    const tree = send(`${base}?subtree=true&watch=true`, { until: events('deleted') });
    // once the snapshot is sent, a deletion follows it
    setTimeout(() => void send(`${base}gone/`, { method: 'DELETE' }), 300);
    const { body } = await tree;
    expect(body).toContain('event: synced\n');
  });

  it('evaluates flags, and streams them', async () => {
    const evaluate = `${address}/v1/evaluate/contract/child/`;
    expect((await send(evaluate, { method: 'POST', ...json({ key: 'vip', attributes: { tier: '3' } }) })).status).toBe(200);
    expect((await send(evaluate, { method: 'POST' })).status).toBe(200);
    expect((await send(evaluate, { method: 'POST', ...json({ key: 1 }) })).status).toBe(400);
    expect((await send(`${address}/v1/evaluate/contract/none/`, { method: 'POST' })).status).toBe(404);
    const stream = await send(`${evaluate}?watch=true`, { method: 'POST', ...json({ key: 'vip' }), until: events('flags') });
    expect(stream.status).toBe(200);
  });

  it('serves history', async () => {
    const history = `${address}/v1/history/contract/child/`;
    const list = await send(history);
    expect(list.status).toBe(200);
    const [latest] = JSON.parse(list.body).data as { revision: number }[];
    expect((await send(`${history}?revision=${latest!.revision}`)).status).toBe(200);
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
    const { key, token } = JSON.parse(created.body).data as { key: { id: string }; token: string };
    expect((await send(`${adminAddress}/v1/keys`, { token })).status).toBe(403);
    expect((await send(`${adminAddress}/v1/keys`, { method: 'POST', token: adminKey, ...json({ name: '', access: 'read' }) })).status).toBe(400);
    expect((await send(`${adminAddress}/v1/keys/${key.id}`, { method: 'DELETE', token: adminKey })).status).toBe(204);
    expect((await send(`${adminAddress}/v1/keys/${key.id}`, { method: 'DELETE', token: adminKey })).status).toBe(404);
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
