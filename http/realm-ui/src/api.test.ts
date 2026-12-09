/// <reference types="node" />
// The Node types are for node:test only; the app itself runs in the browser.
import { beforeEach, test } from 'node:test';
import assert from 'node:assert/strict';
import {
  ConflictError,
  ForbiddenError,
  UNAUTHORIZED_EVENT,
  UnauthorizedError,
  getCatalog,
  getChamber,
  listChambers,
  request,
  saveChamber,
} from './api.ts';

// What the UI sends realm's API, and what it makes of each answer, against a
// fake fetch.

type Call = { url: string; method: string; headers: Record<string, string>; body?: string };
let calls: Call[] = [];
let answer: (call: Call) => Response = () => new Response(null, { status: 500 });
let unauthorized = 0;
const store = new Map<string, string>();

const json = (status: number, body: unknown, headers: Record<string, string> = {}) =>
  new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json', ...headers } });

beforeEach(() => {
  calls = [];
  unauthorized = 0;
  store.clear();
  const win = new EventTarget();
  win.addEventListener(UNAUTHORIZED_EVENT, () => unauthorized++);
  Object.assign(globalThis, {
    window: win,
    localStorage: { getItem: (k: string) => store.get(k) ?? null, setItem: (k: string, v: string) => store.set(k, v) },
    fetch: (url: string, init: RequestInit = {}) => {
      const call = {
        url,
        method: init.method ?? 'GET',
        headers: (init.headers ?? {}) as Record<string, string>,
        body: init.body as string | undefined,
      };
      calls.push(call);
      return Promise.resolve(answer(call));
    },
  });
});

void test('request returns the data and ETag a response carries', async () => {
  answer = () => json(200, { data: { a: 1 } }, { ETag: '"e1"' });
  assert.deepEqual(await request('/v1/x'), { data: { a: 1 }, etag: '"e1"', status: 200 });
  assert.deepEqual(calls[0], { url: '/v1/x', method: 'GET', headers: {}, body: undefined });
});

void test('request sends a JSON body, and the actor of a POST', async () => {
  store.set('realm.actor', 'sam');
  answer = () => new Response(null, { status: 204 });
  assert.deepEqual(await request('/v1/x', { method: 'POST', body: { b: 2 }, headers: { 'If-Match': '"e"' } }), {
    data: undefined,
    etag: null,
    status: 204,
  });
  assert.deepEqual(calls[0], {
    url: '/v1/x',
    method: 'POST',
    headers: { 'Content-Type': 'application/json', 'X-Realm-Actor': 'sam', 'If-Match': '"e"' },
    body: '{"b":2}',
  });
  await request('/v1/x', { method: 'DELETE' });
  assert.deepEqual(calls[1].headers, {}, 'a DELETE carries no actor');
});

void test('a response with a null body has no data', async () => {
  answer = () => new Response('null', { status: 201 });
  assert.deepEqual(await request('/v1/x', { method: 'POST', body: {} }), { data: undefined, etag: null, status: 201 });
});

void test('request returns what orElse gives for a status the caller expects', async () => {
  answer = () => json(404, { errors: ['not found'] });
  assert.deepEqual((await request('/v1/x', { orElse: { 404: [] } })).data, []);
  await assert.rejects(request('/v1/x', { orElse: { 403: [] } }), { message: 'not found' });
});

void test('request throws the error each failure carries', async () => {
  const cases: [number, unknown, new (...args: never[]) => Error, string?][] = [
    [401, {}, UnauthorizedError],
    [403, { errors: ['not allowed to read /x/'] }, ForbiddenError, 'not allowed to read /x/'],
    [412, { errors: ['changed'] }, ConflictError],
    [400, { errors: ['bad', 'worse'] }, Error, 'bad; worse'],
  ];
  for (const [status, body, Kind, message] of cases) {
    answer = () => json(status, body);
    await assert.rejects(request('/v1/x'), (err: Error) => {
      assert.ok(err instanceof Kind, `${status}: ${err.constructor.name}`);
      if (message) assert.equal(err.message, message);
      return true;
    });
  }
  answer = () => new Response('<html>', { status: 502, statusText: 'Bad Gateway' });
  await assert.rejects(request('/v1/x'), { message: 'Bad Gateway' });
  assert.equal(unauthorized, 1, 'a 401 tells the app');
});

void test('callers that expect a failure get their fallback', async () => {
  answer = () => json(404, {});
  assert.deepEqual(await listChambers('/a/'), []);
  answer = () => json(403, {});
  assert.deepEqual(await getCatalog(), {});
  answer = () => json(200, { data: ['b/', '.'] });
  assert.deepEqual(await listChambers('/a/'), ['b/', '.']);
  assert.equal(calls[calls.length - 1].url, '/v1/chambers/a/?list=true');
});

const lineage = {
  inheritable: true,
  layers: [
    { path: '/a/', status: 'ok', rules: { x: { type: 'boolean', value: true }, gone: null } },
    { path: '/', status: 'missing' },
  ],
  sources: { x: '/a/' },
};

void test('getChamber loads a chamber and its lineage from one read', async () => {
  answer = () => json(200, { data: lineage }, { ETag: '"e1"' });
  const got = await getChamber('/a/');
  assert.equal(calls.length, 1);
  assert.equal(got.etag, '"e1"');
  assert.deepEqual(Object.keys(got.own!.rules), ['x'], 'flags written as null are left out');
  assert.deepEqual(
    got.nullFlags.map((f) => f.name),
    ['gone']
  );
  assert.equal(got.lineageError, null);
});

void test('getChamber reads the chamber alone when its lineage is refused', async () => {
  answer = (call) =>
    call.url.endsWith('?inherit=layers')
      ? json(403, { errors: ['not allowed to read the parent chambers of /a/'] })
      : json(200, { data: { rules: {} } }, { ETag: '"e2"' });
  const got = await getChamber('/a/');
  assert.deepEqual(
    calls.map((c) => c.url),
    ['/v1/chambers/a/?inherit=layers', '/v1/chambers/a/?inherit=false']
  );
  assert.ok(got.lineageError instanceof ForbiddenError);
  assert.equal(got.etag, '"e2"');
  assert.deepEqual(got.own, { rules: {} });
});

void test('getChamber reads the chamber alone when a server sends no lineage', async () => {
  answer = (call) =>
    call.url.endsWith('?inherit=layers')
      ? json(200, { data: null })
      : json(200, { data: { rules: {} } }, { ETag: '"e3"' });
  const got = await getChamber('/a/');
  assert.equal(calls.length, 2);
  assert.match(got.lineageError!.message, /doesn't report where inherited flags come from/);
  assert.equal(got.etag, '"e3"');
  assert.deepEqual(got.own, { rules: {} });
});

void test('getChamber of a path with nothing stored', async () => {
  answer = () => json(404, {});
  assert.deepEqual(await getChamber('/a/'), {
    own: null,
    etag: null,
    lineage: null,
    lineageError: null,
    nullFlags: [],
  });
});

void test('saveChamber creates, or replaces what it loaded', async () => {
  answer = () => new Response('null', { status: 201 });
  await saveChamber('/a/', { rules: {} }, null);
  await saveChamber('/a/', { rules: {} }, '"e1"');
  assert.equal(calls[0].headers['If-None-Match'], '*');
  assert.equal(calls[1].headers['If-Match'], '"e1"');
  answer = () => json(412, { errors: ['the chamber was changed by someone else; reload and try again'] });
  await assert.rejects(saveChamber('/a/', { rules: {} }, '"e1"'), ConflictError);
});
