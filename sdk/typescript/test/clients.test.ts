import type { ServerResponse } from 'node:http';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { BrowserClient, contextKeyOf, RealmError, ServerClient, type EvaluationContext } from '../src/index.js';
import { sdkVersion } from '../src/version.js';
import { defined } from './defined.js';
import { errorSpy, fakeRealm, fetchFrom } from './fake-realm.js';

const betaOn = { rules: { beta: { type: 'boolean', value: true } } };

const betaOff = { rules: { beta: { type: 'boolean', value: false } } };

const isWatch = (req: { url: string }) => req.url.endsWith('?watch=true');

// answer answers a request with status and body, as a gateway, proxy, or
// maintenance page in front of the server might.
function answer(res: ServerResponse, status: number, body: string, headers: Record<string, string> = {}) {
  res.writeHead(status, { 'Content-Type': 'application/json', ...headers });
  res.end(body);
  return true;
}

// shortestWaits makes every backoff and jitter take its shortest value, so
// tests that wait for retries are quick and their timing exact.
function shortestWaits() {
  const random = vi.spyOn(Math, 'random').mockReturnValue(0);
  cleanup.push(() => random.mockRestore());
}

// fakeClock makes time the test's, which advances it. Real connections do not
// follow it, so such a test serves its client from a memoryRealm.
function fakeClock() {
  vi.useFakeTimers();
  cleanup.push(() => vi.useRealTimers());
}

// memoryRealm answers a client's fetch without a network: a read with
// chamber, and a watch with what watch returns.
function memoryRealm() {
  const requests: ('read' | 'watch')[] = [];
  const realm = {
    chamber: betaOff,
    watch: (): Response => new Response(null, { status: 404 }),
    count: (kind: 'read' | 'watch') => requests.filter((r) => r === kind).length,
    fetch: fetchFrom((url): Response => {
      const watch = isWatch({ url: url.href });
      requests.push(watch ? 'watch' : 'read');
      return watch ? realm.watch() : Response.json({ data: realm.chamber });
    }),
  };
  return realm;
}

// onlineEvents stands in for window's online event, returning the target to
// dispatch it on and the listeners registered.
function onlineEvents() {
  const target = new EventTarget();
  const listeners = new Set<unknown>();
  vi.stubGlobal('addEventListener', (type: string, fn: EventListener) => {
    listeners.add(fn);
    target.addEventListener(type, fn);
  });
  vi.stubGlobal('removeEventListener', (type: string, fn: EventListener) => {
    listeners.delete(fn);
    target.removeEventListener(type, fn);
  });
  cleanup.push(() => vi.unstubAllGlobals());
  return { target, listeners };
}

let cleanup: (() => unknown)[] = [];
afterEach(async () => {
  for (const fn of cleanup.reverse()) await fn();
  cleanup = [];
});

async function setup() {
  const realm = await fakeRealm();
  cleanup.push(realm.close);
  return realm;
}

describe('ServerClient', () => {
  it('loads the chamber, evaluates locally, and follows the stream', async () => {
    const realm = await setup();
    const client = new ServerClient({ address: realm.address, token: 'realm_a_b', path: '/prod/web' });
    cleanup.push(() => client.stop());
    await client.start();

    expect(client.bool('beta', { key: 'u1' }, true)).toBe(false);
    expect(client.string('beta', undefined, 'fallback')).toBe('fallback'); // wrong type
    expect(client.bool('missing', undefined, true)).toBe(true);
    expect(realm.requests[0]).toMatchObject({ method: 'GET', url: '/v1/chambers/prod/web/', auth: 'Bearer realm_a_b' });

    const changed = vi.fn();
    client.subscribe(changed);
    await vi.waitFor(() => expect(realm.streams.size).toBe(1));
    realm.publish(betaOn);
    await vi.waitFor(() => expect(client.bool('beta', {}, false)).toBe(true));
    expect(changed).toHaveBeenCalledTimes(1);
  });

  it('pins one chamber for a context, as the Go SDK pins one to a request', async () => {
    const realm = await setup();
    realm.setRevision('3');
    const client = new ServerClient({ address: realm.address, path: '/prod/web' });
    cleanup.push(() => client.stop());

    // before a chamber arrives there is none to pin: each read picks again
    const early = client.pin({ key: 'u1' });
    expect(early.bool('beta', true)).toBe(true);
    await client.start();
    expect(early.bool('beta', true)).toBe(false);

    const pinned = client.pin({ key: 'u1' });
    await vi.waitFor(() => expect(realm.streams.size).toBe(1));
    realm.setRevision('4');
    realm.publish(betaOn);
    await vi.waitFor(() => expect(client.bool('beta', { key: 'u1' }, false)).toBe(true));
    // the pinned reads still agree with each other
    expect(pinned.bool('beta', true)).toBe(false);
    expect(pinned.allFlags()).toEqual({ beta: { type: 'boolean', value: false } });
    expect(pinned.revision()).toBe(3);
    expect(pinned.chamberPath()).toBe('/prod/web/');
    expect(pinned.string('beta', 'fallback')).toBe('fallback'); // wrong type
    expect(client.pin({ key: 'u1' }).revision()).toBe(4);
  });

  describe('validUntil', () => {
    const at = (iso: string) => vi.setSystemTime(new Date(iso));
    const sale = {
      type: 'boolean',
      value: false,
      targeting: [
        {
          clauses: [{ attribute: 'key', op: 'in', values: ['u1'] }],
          value: true,
          schedule: { start: '2026-11-04T14:00:00Z', end: '2026-11-04T17:00:00Z' },
        },
      ],
    };
    // only the clock is fake: the client's requests need real timers
    async function saleClient() {
      vi.useFakeTimers({ toFake: ['Date'] });
      cleanup.push(() => vi.useRealTimers());
      at('2026-11-04T13:00:00Z');
      const realm = await setup();
      realm.publish({ rules: { sale } });
      const client = new ServerClient({ address: realm.address, path: '/prod/web' });
      cleanup.push(() => client.stop());
      return client;
    }

    it('says when a schedule of the pinned chamber next starts or ends', async () => {
      const client = await saleClient();
      await client.start();
      expect(client.pin({ key: 'u1' }).validUntil()).toEqual(new Date('2026-11-04T14:00:00Z'));
      // whether or not the rule matches the context
      expect(client.pin({ key: 'u2' }).validUntil()).toEqual(new Date('2026-11-04T14:00:00Z'));
      at('2026-11-04T14:00:00Z');
      expect(client.pin().validUntil()).toEqual(new Date('2026-11-04T17:00:00Z'));
      at('2026-11-04T17:00:00Z');
      expect(client.pin().validUntil()).toBeUndefined();
    });

    it('counts from when the chamber was pinned, so that a page never outlives what it read', async () => {
      const client = await saleClient();
      await client.start();
      at('2026-11-04T16:59:59.999Z');
      const flags = client.pin({ key: 'u1' });
      expect(flags.bool('sale', false)).toBe(true);
      at('2026-11-04T17:00:00Z');
      expect(flags.validUntil()).toEqual(new Date('2026-11-04T17:00:00Z'));
    });

    it('is when pin was called, before the first load, so that nobody keeps fallbacks', async () => {
      const client = await saleClient();
      const early = client.pin();
      expect(early.string('banner', 'fallback')).toBe('fallback');
      expect(early.validUntil()).toEqual(new Date('2026-11-04T13:00:00Z'));
      await client.start();
      at('2026-11-04T13:30:00Z');
      // what was read before the load is no truer after it
      expect(early.validUntil()).toEqual(new Date('2026-11-04T13:00:00Z'));
      expect(client.pin().validUntil()).toEqual(new Date('2026-11-04T14:00:00Z'));
    });
  });

  it('reports the flags it cannot serve once each, as the Go SDK logs them', async () => {
    const realm = await setup();
    // its rules have a shape this SDK cannot read
    const future = { type: 'future', value: 1, targeting: { any: 'shape' } };
    const regex = {
      type: 'boolean',
      value: false,
      targeting: [{ clauses: [{ attribute: 'key', op: 'matches', values: ['^u'] }], value: true }],
    };
    realm.publish({ rules: { beta: { type: 'boolean', value: false }, future, regex } });
    const onError = errorSpy();
    const client = new ServerClient({ address: realm.address, path: '/prod/web', onError });
    cleanup.push(() => client.stop());
    await client.start();
    expect(onError).toHaveBeenCalledTimes(1);
    expect(onError.mock.calls[0]?.[0].message).toMatch(/in \/prod\/web\/ use .*: future, regex; .*upgrade the SDK/);
    // both still read as the Go SDK reads them
    expect(client.number('future', {}, 7)).toBe(7);
    expect(client.bool('regex', { key: 'u1' }, true)).toBe(false);

    await vi.waitFor(() => expect(realm.streams.size).toBe(1));
    realm.publish({ rules: { future, regex, other: future } });
    await vi.waitFor(() => expect(client.number('other', {}, 7)).toBe(7));
    await vi.waitFor(() => expect(onError).toHaveBeenCalledTimes(2));
    expect(onError.mock.calls[1]?.[0].message).toMatch(/: other;/);
  });

  it('reconnects when the stream drops', async () => {
    const realm = await setup();
    const client = new ServerClient({ address: realm.address, path: '/', onError: () => {} });
    cleanup.push(() => client.stop());
    await client.start();
    await vi.waitFor(() => expect(realm.streams.size).toBe(1));

    realm.dropStreams();
    await vi.waitFor(() => expect(realm.streams.size).toBe(0));
    await vi.waitFor(() => expect(realm.streams.size).toBe(1), { timeout: 3000 });
    realm.publish(betaOn);
    await vi.waitFor(() => expect(client.bool('beta', {}, false)).toBe(true));
  });

  it('rejects start when the server refuses', async () => {
    const realm = await setup();
    realm.setStatus(403);
    const client = new ServerClient({ address: realm.address, path: '/', onError: () => {} });
    // a rejected start keeps retrying in the background until stopped
    cleanup.push(() => client.stop());
    const err = await client.start().catch((e: unknown) => e);
    expect(err).toBeInstanceOf(RealmError);
    expect(err).toMatchObject({ status: 403, message: 'not allowed' });
  });

  it('stops a stream started again before the first load finished', async () => {
    const realm = await setup();
    const client = new ServerClient({ address: realm.address, path: '/' });
    cleanup.push(() => client.stop());
    const first = client.start();
    const waiting = client.start();
    client.stop();
    await Promise.all([
      expect(first).rejects.toThrow('the client was stopped before its first load ended'),
      expect(waiting).rejects.toThrow('the client was stopped before its first load ended'),
      client.start(),
    ]);
    await vi.waitFor(() => expect(realm.streams.size).toBe(1));

    client.stop();
    await vi.waitFor(() => expect(realm.streams.size).toBe(0));
  });

  it('resolves a start whose first load a listener answers with stop', async () => {
    const realm = await setup();
    const client = new ServerClient({ address: realm.address, path: '/' });
    cleanup.push(() => client.stop());
    client.subscribe(() => client.stop());
    await expect(client.start()).resolves.toBeUndefined();
    expect(client.isReady()).toBe(true);
  });

  it('reads a flag of each type as its getter does', async () => {
    const realm = await setup();
    const quota = { limit: 5 };
    realm.publish({
      rules: {
        on: { type: 'boolean', value: true },
        msg: { type: 'string', value: 'hi' },
        rate: { type: 'number', value: 2 },
        quota: { type: 'custom', value: quota },
      },
    });
    const client = new ServerClient({ address: realm.address, path: '/', streaming: false });
    cleanup.push(() => client.stop());
    await client.start();

    const pin = client.pin();
    expect([client.read('boolean', 'on', {}, false), pin.read('boolean', 'on', false)]).toEqual([{ value: true }, { value: true }]);
    expect([client.read('string', 'msg', {}, ''), pin.read('string', 'msg', '')]).toEqual([{ value: 'hi' }, { value: 'hi' }]);
    expect([client.read('number', 'rate', {}, 0), pin.read('number', 'rate', 0)]).toEqual([{ value: 2 }, { value: 2 }]);
    // a copy, as json returns
    client.read('custom', 'quota', {}, { limit: 0 }).value.limit = 9;
    pin.read('custom', 'quota', { limit: 0 }).value.limit = 9;
    expect(client.json('quota', {}, { limit: 0 })).toEqual(quota);
  });

  it('keeps retrying the stream after a failed first load', async () => {
    const realm = await setup();
    realm.setStatus(503);
    const client = new ServerClient({ address: realm.address, path: '/', onError: () => {} });
    cleanup.push(() => client.stop());
    await expect(client.start()).rejects.toMatchObject({ status: 503 });

    realm.setStatus(200);
    realm.publish(betaOn);
    await vi.waitFor(() => expect(client.bool('beta', {}, false)).toBe(true), { timeout: 3000 });
    expect(realm.streams.size).toBe(1);
  });

  it('keeps retrying the poll after a failed first load', async () => {
    const realm = await setup();
    realm.setStatus(503);
    const client = new ServerClient({ address: realm.address, path: '/', streaming: false, pollingInterval: 60_000, onError: () => {} });
    cleanup.push(() => client.stop());
    await expect(client.start()).rejects.toMatchObject({ status: 503 });

    realm.setStatus(200);
    realm.publish(betaOn);
    // well before the polling interval
    await vi.waitFor(() => expect(client.bool('beta', {}, false)).toBe(true), { timeout: 3000 });
  });

  it('returns the first load to a start called again while it is in flight', async () => {
    const realm = await setup();
    realm.publish(betaOn);
    const client = new ServerClient({ address: realm.address, path: '/' });
    cleanup.push(() => client.stop());
    const first = client.start();
    await client.start();
    expect(client.bool('beta', {}, false)).toBe(true);
    await first;

    client.stop();
    realm.setStatus(403);
    const failed = client.start();
    await expect(client.start()).rejects.toMatchObject({ status: 403 });
    await expect(failed).rejects.toMatchObject({ status: 403 });
  });

  it('times out requests and stream connects that hang', async () => {
    const realm = await setup();
    realm.setHang(true);
    const onError = errorSpy();
    const client = new ServerClient({ address: realm.address, path: '/', requestTimeout: 100, onError });
    cleanup.push(() => client.stop());
    await expect(client.start()).rejects.toThrow('the realm server did not respond within 100 ms');

    // the stream's connect, retried after a backoff, times out too
    await vi.waitFor(() => expect(onError).toHaveBeenCalled(), { timeout: 3000 });
    expect(onError.mock.calls[0]?.[0]).toMatchObject({ message: 'the realm server did not respond within 100 ms' });

    realm.setHang(false);
    realm.publish(betaOn);
    await vi.waitFor(() => expect(client.bool('beta', {}, false)).toBe(true), { timeout: 5000 });
  });

  it('polls when streaming is off', async () => {
    const realm = await setup();
    const client = new ServerClient({ address: realm.address, path: '/', streaming: false, pollingInterval: 20 });
    cleanup.push(() => client.stop());
    await client.start();
    realm.publish(betaOn);
    await vi.waitFor(() => expect(client.bool('beta', {}, false)).toBe(true));
    expect(realm.streams.size).toBe(0);
  });

  it('sends User-Agent realm-ts/<version> on requests and streams', async () => {
    const agents: (string | null)[] = [];
    const client = new ServerClient({
      address: 'http://127.0.0.1:8080',
      path: '/prod/web',
      fetch: fetchFrom((_url, init) => {
        agents.push(new Headers(init?.headers).get('User-Agent'));
        const accept = new Headers(init?.headers).get('Accept');
        if (accept === 'text/event-stream') {
          return new Response('', { headers: { 'Content-Type': 'text/event-stream' } });
        }
        return new Response(JSON.stringify({ data: betaOff }));
      }),
    });
    cleanup.push(() => client.stop());
    await client.start();
    await vi.waitFor(() => expect(agents.length).toBeGreaterThanOrEqual(2));
    expect(agents).toEqual(agents.map(() => `realm-ts/${sdkVersion}`));
  });
});

describe('BrowserClient', () => {
  it('does not set User-Agent', async () => {
    const agents: (string | null)[] = [];
    const client = new BrowserClient({
      address: 'http://127.0.0.1:8080',
      path: '/prod/web',
      streaming: false,
      fetch: fetchFrom((_url, init) => {
        agents.push(new Headers(init?.headers).get('User-Agent'));
        return new Response(JSON.stringify({ data: { flags: {} } }));
      }),
    });
    cleanup.push(() => client.stop());
    await client.start();
    expect(agents).toEqual([null]);
  });

  it('evaluates on the server, streams changes, and re-evaluates on identify', async () => {
    const realm = await setup();
    const client = new BrowserClient({ address: realm.address, token: 'realm_c_d', path: 'prod/web/', context: { key: 'u1' } });
    cleanup.push(() => client.stop());
    await client.start();

    expect(client.bool('beta', true)).toBe(false);
    expect(realm.requests[0]).toMatchObject({
      method: 'POST',
      url: '/v1/evaluate/prod/web/',
      auth: 'Bearer realm_c_d',
      body: '{"key":"u1"}',
    });

    const changed = vi.fn();
    client.subscribe(changed);
    await client.identify({ key: 'vip' });
    expect(client.bool('beta', false)).toBe(true);
    // the stream for the old context is closed; one remains for "vip"
    await vi.waitFor(() => expect(realm.streams.size).toBe(1));
    expect(realm.requests.at(-1)?.body).toBe('{"key":"vip"}');

    await client.identify({ key: 'u1' });
    await vi.waitFor(() => expect(realm.streams.size).toBe(1));
    realm.publish(betaOn);
    await vi.waitFor(() => expect(client.bool('beta', false)).toBe(true));
    // three value changes, plus readiness dropping on each identify
    expect(changed).toHaveBeenCalledTimes(5);
  });

  it('stops a stream started again before the first evaluation finished', async () => {
    const realm = await setup();
    const client = new BrowserClient({ address: realm.address });
    cleanup.push(() => client.stop());
    const first = client.start();
    client.stop();
    await client.start();
    await expect(first).resolves.toBeUndefined();
    await vi.waitFor(() => expect(realm.streams.size).toBe(1));

    client.stop();
    await vi.waitFor(() => expect(realm.streams.size).toBe(0));
  });

  it('serves fallbacks, not the previous context, when identify fails, and keeps retrying', async () => {
    const realm = await setup();
    const client = new BrowserClient({ address: realm.address, context: { key: 'vip' }, onError: () => {} });
    cleanup.push(() => client.stop());
    await client.start();
    expect(client.isReady()).toBe(true);
    expect(client.bool('beta', false)).toBe(true);

    realm.setStatus(500);
    await expect(client.identify({ key: 'u1' })).rejects.toMatchObject({ status: 500 });
    expect(client.isReady()).toBe(false);
    expect(client.allFlags()).toEqual({});
    expect(client.bool('beta', false)).toBe(false);

    realm.setStatus(200);
    await vi.waitFor(() => expect(client.isReady()).toBe(true), { timeout: 3000 });
    expect(client.allFlags()).toEqual({ beta: { type: 'boolean', value: false } });
    expect(realm.requests.at(-1)?.body).toBe('{"key":"u1"}');
  });

  it('never serves the previous context while the new evaluation is pending', async () => {
    const realm = await setup();
    const client = new BrowserClient({ address: realm.address, context: { key: 'vip' }, onError: () => {} });
    cleanup.push(() => client.stop());
    await client.start();
    expect(client.bool('beta', false)).toBe(true);

    realm.setHang(true);
    const pending = client.identify({ key: 'u1' });
    // synchronously after identify: fallbacks, not vip's values
    expect(client.isReady()).toBe(false);
    expect(client.bool('beta', false)).toBe(false);
    realm.setHang(false);
    client.stop();
    await pending.catch(() => {});
  });

  it('keeps last known values for the same context when a restart fails', async () => {
    const realm = await setup();
    const client = new BrowserClient({ address: realm.address, context: { key: 'vip' }, onError: () => {} });
    cleanup.push(() => client.stop());
    await client.start();
    client.stop();

    realm.setStatus(503);
    await expect(client.start()).rejects.toMatchObject({ status: 503 });
    expect(client.isReady()).toBe(true);
    expect(client.bool('beta', false)).toBe(true);
  });

  it('returns the first evaluation to a start called again while it is in flight', async () => {
    const realm = await setup();
    const client = new BrowserClient({ address: realm.address, context: { key: 'vip' } });
    cleanup.push(() => client.stop());
    void client.start();
    await client.start();
    expect(client.isReady()).toBe(true);
    expect(client.bool('beta', false)).toBe(true);
  });

  it('isolates a subscriber that throws', async () => {
    const realm = await setup();
    const consoleError = vi.spyOn(console, 'error').mockImplementation(() => {});
    cleanup.push(() => consoleError.mockRestore());
    const client = new BrowserClient({ address: realm.address });
    cleanup.push(() => client.stop());
    await client.start();
    await vi.waitFor(() => expect(realm.streams.size).toBe(1));

    client.subscribe(() => {
      throw new Error('boom');
    });
    const changed = vi.fn();
    client.subscribe(changed);
    realm.publish(betaOn);
    await vi.waitFor(() => expect(changed).toHaveBeenCalledTimes(1));
    expect(client.bool('beta', false)).toBe(true);
    expect(consoleError).toHaveBeenCalledWith('[realm] a subscriber threw', expect.objectContaining({ message: 'boom' }));

    // the stream survived: another change arrives without a reconnect
    realm.publish({ rules: { beta: { type: 'boolean', value: false } } });
    await vi.waitFor(() => expect(changed).toHaveBeenCalledTimes(2));
    expect(realm.requests.filter((r) => r.url.endsWith('?watch=true'))).toHaveLength(1);
  });

  it('reconnects as soon as the browser comes back online', async () => {
    shortestWaits();
    const realm = await setup();
    const { target, listeners } = onlineEvents();

    realm.setStatus(503);
    const client = new BrowserClient({ address: realm.address, onError: () => {} });
    cleanup.push(() => client.stop());
    await expect(client.start()).rejects.toMatchObject({ status: 503 });
    // the first retry fails too; the next waits a second
    await vi.waitFor(() => expect(realm.requests).toHaveLength(2), { timeout: 3000 });
    await vi.waitFor(() => expect(listeners.size).toBe(1));

    realm.setStatus(200);
    target.dispatchEvent(new Event('online'));
    await vi.waitFor(() => expect(client.isReady()).toBe(true), { timeout: 500 });
    expect(listeners.size).toBe(0);

    // stop removes the listener of a client waiting to retry
    realm.setStatus(503);
    const other = new BrowserClient({ address: realm.address, onError: () => {} });
    cleanup.push(() => other.stop());
    await expect(other.start()).rejects.toMatchObject({ status: 503 });
    await vi.waitFor(() => expect(listeners.size).toBe(1));
    other.stop();
    expect(listeners.size).toBe(0);
  });

  it('spreads out reconnecting when the browser comes back online', async () => {
    vi.spyOn(Math, 'random').mockReturnValue(0.5);
    cleanup.push(() => vi.mocked(Math.random).mockRestore());
    const realm = await setup();
    const { target, listeners } = onlineEvents();

    realm.setStatus(503);
    const client = new BrowserClient({ address: realm.address, onError: () => {} });
    cleanup.push(() => client.stop());
    await expect(client.start()).rejects.toMatchObject({ status: 503 });
    // the first retry fails too; the next waits a second and a half
    await vi.waitFor(() => expect(realm.requests).toHaveLength(2), { timeout: 3000 });
    await vi.waitFor(() => expect(listeners.size).toBe(1));

    realm.setStatus(200);
    const online = Date.now();
    target.dispatchEvent(new Event('online'));
    await vi.waitFor(() => expect(client.isReady()).toBe(true), { timeout: 2000 });
    // half of the second it may wait after the event, not at once or after the backoff
    const waited = defined(realm.requests.at(-1)).at - online;
    expect(waited).toBeGreaterThanOrEqual(450);
    expect(waited).toBeLessThan(1200);
  });

  it('identify before start only sets the context', async () => {
    const realm = await setup();
    const client = new BrowserClient({ address: realm.address, streaming: false });
    cleanup.push(() => client.stop());
    await client.identify({ key: 'vip' });
    expect(realm.requests).toHaveLength(0);
    await client.start();
    expect(client.bool('beta', false)).toBe(true);
  });
});

describe('the address and path', () => {
  it.each([
    ['https://gw.example.com', 'https://gw.example.com'],
    ['https://gw.example.com/', 'https://gw.example.com'],
    ['https://gw.example.com//', 'https://gw.example.com'],
    ['https://gw.example.com/realm', 'https://gw.example.com/realm'],
    ['https://gw.example.com/realm/', 'https://gw.example.com/realm'],
    ['https://gw.example.com/a%20b/realm/?x=1#y', 'https://gw.example.com/a%20b/realm'],
    ['https://gw.example.com//realm/', 'https://gw.example.com//realm'],
  ])('asks the server at %s below its path', async (address, base) => {
    const asked: string[] = [];
    const fetch = fetchFrom((url) => {
      asked.push(url.href);
      if (isWatch({ url: url.href })) return new Response(null, { status: 404 });
      return Response.json({ data: url.href.includes('/v1/evaluate/') ? { flags: {} } : { rules: {} } });
    });
    const clients = [
      new ServerClient({ address, path: '/prod/x?y/', fetch, streaming: false, onError: () => {} }),
      new ServerClient({ address, path: '/prod/', fetch, onError: () => {} }),
      new BrowserClient({ address, path: '/prod/', fetch, streaming: false, onError: () => {} }),
    ];
    for (const client of clients) {
      cleanup.push(() => client.stop());
      await client.start();
    }
    await vi.waitFor(() => expect(asked).toContain(`${base}/v1/chambers/prod/?watch=true`));
    expect(asked).toContain(`${base}/v1/chambers/prod/x%3Fy/`);
    expect(asked).toContain(`${base}/v1/evaluate/prod/`);
    for (const url of asked) expect(url.startsWith(`${base}/v1/`), url).toBe(true);
  });

  it.each(['localhost:8080', 'realm.example.com', 'https://', ''])('refuses the address %j', (address) => {
    expect(() => new ServerClient({ address, path: '/prod/' })).toThrow(TypeError);
    expect(() => new BrowserClient({ address, path: '/prod/' })).toThrow(TypeError);
  });

  it('refuses a path with a parent reference in a BrowserClient too', () => {
    expect(() => new BrowserClient({ address: 'https://realm.example.com', path: '/a/../b/' })).toThrow(TypeError);
  });
});

describe('revision', () => {
  it('reports the ServerClient chamber revision, loaded and streamed', async () => {
    const realm = await setup();
    const client = new ServerClient({ address: realm.address, path: '/' });
    cleanup.push(() => client.stop());
    expect(client.revision()).toBeUndefined();
    realm.setRevision('41');
    await client.start();
    expect(client.revision()).toBe(41);

    await vi.waitFor(() => expect(realm.streams.size).toBe(1));
    realm.setRevision('42');
    realm.publish(betaOn);
    await vi.waitFor(() => expect(client.revision()).toBe(42));
    expect(client.bool('beta', {}, false)).toBe(true);

    // the same chamber at a newer revision updates only the revision
    const changed = vi.fn();
    client.subscribe(changed);
    realm.setRevision('43');
    realm.publish(betaOn);
    await vi.waitFor(() => expect(client.revision()).toBe(43));
    expect(changed).not.toHaveBeenCalled();

    // an event without one leaves the revision unknown
    realm.setRevision(undefined);
    realm.publish({ rules: {} });
    await vi.waitFor(() => expect(client.bool('beta', {}, false)).toBe(false));
    expect(client.revision()).toBeUndefined();
  });

  it('reports the ServerClient revision when polling', async () => {
    const realm = await setup();
    realm.setRevision('7');
    const client = new ServerClient({ address: realm.address, path: '/', streaming: false });
    cleanup.push(() => client.stop());
    await client.start();
    expect(client.revision()).toBe(7);
  });

  it('reports the BrowserClient revision only for values from the server', async () => {
    const realm = await setup();
    realm.setRevision('5');
    const client = new BrowserClient({ address: realm.address, context: { key: 'u1' }, bootstrap: { beta: { type: 'boolean', value: true } } });
    cleanup.push(() => client.stop());
    expect(client.source()).toBe('bootstrap');
    expect(client.revision()).toBeUndefined();
    await client.start();
    expect(client.revision()).toBe(5);

    await vi.waitFor(() => expect(realm.streams.size).toBe(1));
    realm.setRevision('6');
    realm.publish(betaOn);
    await vi.waitFor(() => expect(client.revision()).toBe(6));

    // until the new context's evaluation arrives, its values are not the server's
    realm.setHang(true);
    void client.identify({ key: 'u2' }).catch(() => {});
    expect(client.revision()).toBeUndefined();
  });
});

describe('a server answering without data', () => {
  it.each(['{}', '{"data":null}', '{"data":{"rules":null}}', '{"data":[]}', 'null'])(
    'keeps the last chamber after %s',
    async (body) => {
      const realm = await setup();
      realm.publish(betaOn);
      const onError = errorSpy();
      const client = new ServerClient({ address: realm.address, path: '/', streaming: false, pollingInterval: 10, onError });
      cleanup.push(() => client.stop());
      await client.start();

      realm.intercept((_req, res) => answer(res, 200, body));
      await vi.waitFor(() => expect(onError).toHaveBeenCalled());
      expect(onError.mock.calls[0]?.[0]).toMatchObject({ message: 'the server did not return a chamber' });
      expect(client.isReady()).toBe(true);
      expect(client.bool('beta', {}, false)).toBe(true);
      expect(client.allFlags()).toEqual({ beta: { type: 'boolean', value: true } });
    },
  );

  // one flag the Go SDK would refuse to read refuses the whole chamber
  const refused = {
    rules: {
      beta: { type: 'boolean', value: false },
      bad: { type: 'boolean', value: false, targeting: [{ value: true, rollout: { percentage: 150 } }] },
    },
  };

  it.each([false, true])('keeps the last chamber when one arrives that cannot be read (streaming: %s)', async (streaming) => {
    const realm = await setup();
    realm.publish(betaOn);
    const onError = errorSpy();
    const client = new ServerClient({ address: realm.address, path: '/', streaming, pollingInterval: 10, onError });
    cleanup.push(() => client.stop());
    await client.start();
    if (streaming) await vi.waitFor(() => expect(realm.streams.size).toBe(1));

    realm.publish(refused);
    await vi.waitFor(() => expect(onError).toHaveBeenCalled());
    const err = onError.mock.calls[0]?.[0] as Error;
    expect(err).toBeInstanceOf(RealmError);
    expect(err.message).toMatch(/flag "bad": .*rollout percentage 150/);
    expect(client.bool('beta', {}, false)).toBe(true);
    expect(client.allFlags()).toEqual({ beta: { type: 'boolean', value: true } });
  });

  it('rejects a first load of a chamber that cannot be read', async () => {
    const realm = await setup();
    realm.publish(refused);
    const client = new ServerClient({ address: realm.address, path: '/', onError: () => {} });
    cleanup.push(() => client.stop());
    await expect(client.start()).rejects.toThrow('flag "bad"');
    expect(client.isReady()).toBe(false);
    expect(client.bool('beta', {}, true)).toBe(true);
  });

  it('rejects a first load without a chamber, and getters return their fallbacks', async () => {
    const realm = await setup();
    realm.intercept((_req, res) => answer(res, 200, '{}'));
    const client = new ServerClient({ address: realm.address, path: '/', onError: () => {} });
    cleanup.push(() => client.stop());
    await expect(client.start()).rejects.toThrow('the server did not return a chamber');
    expect(client.isReady()).toBe(false);
    expect(client.bool('beta', {}, true)).toBe(true);
    expect(client.json('beta', {}, 'fallback')).toBe('fallback');
    expect(client.allFlags()).toEqual({});
  });

  it('keeps the last evaluation after a response without one', async () => {
    const realm = await setup();
    const onError = errorSpy();
    const options = { address: realm.address, context: { key: 'vip' }, streaming: false, pollingInterval: 10, onError };
    const client = new BrowserClient(options);
    cleanup.push(() => client.stop());
    await client.start();

    realm.intercept((_req, res) => answer(res, 200, '{"data":{"flags":null}}'));
    await vi.waitFor(() => expect(onError).toHaveBeenCalled());
    expect(onError.mock.calls[0]?.[0]).toMatchObject({ message: 'the server did not return an evaluation' });
    expect(client.isReady()).toBe(true);
    expect(client.bool('beta', false)).toBe(true);
    expect(client.allFlags()).toEqual({ beta: { type: 'boolean', value: true } });
  });
});

describe('refreshing', () => {
  it.each([true, false])('carries on when onError throws (streaming: %s)', async (streaming) => {
    shortestWaits();
    const realm = await setup();
    const unhandled = vi.fn();
    process.on('unhandledRejection', unhandled);
    cleanup.push(() => process.off('unhandledRejection', unhandled));
    const consoleError = vi.spyOn(console, 'error').mockImplementation(() => {});
    cleanup.push(() => consoleError.mockRestore());

    realm.setStatus(503);
    const onError = vi.fn(() => {
      throw new Error('boom');
    });
    const client = new ServerClient({ address: realm.address, path: '/', streaming, pollingInterval: 10, onError });
    cleanup.push(() => client.stop());
    await expect(client.start()).rejects.toMatchObject({ status: 503 });
    await vi.waitFor(() => expect(onError).toHaveBeenCalled(), { timeout: 3000 });

    realm.setStatus(200);
    realm.publish(betaOn);
    await vi.waitFor(() => expect(client.bool('beta', {}, false)).toBe(true), { timeout: 5000 });
    expect(consoleError).toHaveBeenCalledWith('[realm] onError threw', expect.objectContaining({ message: 'boom' }));
    expect(unhandled).not.toHaveBeenCalled();
  });

  it('polls while the stream keeps failing, until it delivers again', async () => {
    fakeClock();
    shortestWaits();
    // a server at its cap on open streams: requests work, streams get 503
    const realm = memoryRealm();
    realm.watch = () => Response.json({ errors: ['too many open streams; try again later'] }, { status: 503 });
    const onError = errorSpy();
    const client = new ServerClient({ address: 'http://realm.test', path: '/', fetch: realm.fetch, pollingInterval: 50, onError });
    cleanup.push(() => client.stop());
    await client.start();

    // the third failure in a row, after waits of 0.5 and 1 s, starts the polls
    realm.chamber = betaOn;
    await vi.advanceTimersByTimeAsync(1_600);
    expect(client.bool('beta', {}, false)).toBe(true);
    expect(realm.count('watch')).toBeGreaterThanOrEqual(3);
    // the stream's failures, once: the polls succeed
    expect(onError.mock.calls.map(([e]) => e.message)).toEqual(['too many open streams; try again later']);

    // once the stream delivers again (just after the server opens it), polling stops
    realm.watch = () =>
      new Response(
        new ReadableStream({
          start: (c) => c.enqueue(new TextEncoder().encode(`event: chamber\ndata: ${JSON.stringify(betaOff)}\n\n`)),
        }),
        { headers: { 'Content-Type': 'text/event-stream' } },
      );
    await vi.advanceTimersByTimeAsync(2_000);
    expect(client.bool('beta', {}, true)).toBe(false);
    const polls = realm.count('read');
    await vi.advanceTimersByTimeAsync(30_000);
    expect(realm.count('read')).toBe(polls);
  });

  it.each([true, false])('reports a failed first load once, and notes the recovery (streaming: %s)', async (streaming) => {
    shortestWaits();
    const realm = await setup();
    const warn = vi.spyOn(console, 'warn').mockImplementation(() => {});
    const info = vi.spyOn(console, 'info').mockImplementation(() => {});
    cleanup.push(() => {
      warn.mockRestore();
      info.mockRestore();
    });

    realm.setStatus(503);
    const client = new ServerClient({ address: realm.address, path: '/', streaming, pollingInterval: 10 });
    cleanup.push(() => client.stop());
    // start rejects with the failure, and onError (console.warn by default) hears of it too
    await expect(client.start()).rejects.toMatchObject({ status: 503 });
    expect(warn).toHaveBeenCalledTimes(1);
    // retries that fail the same way are not reported again
    await vi.waitFor(() => expect(realm.requests.length).toBeGreaterThanOrEqual(3), { timeout: 5000 });
    expect(warn).toHaveBeenCalledTimes(1);

    realm.setStatus(200);
    realm.publish(betaOn);
    await vi.waitFor(() => expect(client.bool('beta', {}, false)).toBe(true), { timeout: 5000 });
    await vi.waitFor(() => expect(info).toHaveBeenCalledWith('[realm] recovered: refreshing works again'), {
      timeout: 5000,
    });
  }, 15_000);

  it('reports an outage once, across the stream and its fallback polling', async () => {
    shortestWaits();
    const realm = await setup();
    const onError = errorSpy();
    const client = new ServerClient({ address: realm.address, path: '/', pollingInterval: 20, onError });
    cleanup.push(() => client.stop());
    await client.start();
    await vi.waitFor(() => expect(realm.streams.size).toBe(1), { timeout: 5000 });

    // everything fails the same way: the stream, and the polling that joins it
    realm.intercept((_req, res) => answer(res, 503, '{"errors":["down for maintenance"]}'));
    realm.dropStreams();
    const polls = () => realm.requests.filter((r) => !isWatch(r)).length;
    const before = polls();
    await vi.waitFor(() => expect(polls()).toBeGreaterThanOrEqual(before + 3), { timeout: 10_000 });
    // the dropped stream is its own failure; the outage, which the stream and the polling both hit, is reported once
    const messages = onError.mock.calls.map(([e]) => e.message);
    expect(messages.filter((m) => m === 'down for maintenance')).toHaveLength(1);
    expect(messages.at(-1)).toBe('down for maintenance');
  }, 15_000);

  it('reports each failure once when the stream and its fallback polling fail in different ways', async () => {
    shortestWaits();
    const realm = await setup();
    // a sign-in page in front of the server: requests get no JSON, and the stream no event stream
    realm.intercept((_req, res) => answer(res, 200, '<html>sign in</html>', { 'Content-Type': 'text/html' }));
    const onError = errorSpy();
    const client = new ServerClient({ address: realm.address, path: '/', pollingInterval: 20, onError });
    cleanup.push(() => client.stop());
    await expect(client.start()).rejects.toThrow('the server did not return JSON');

    // the stream fails until the polling joins it, then once more; the polling fails in between
    const watches = () => realm.requests.filter(isWatch).length;
    const polls = () => realm.requests.filter((r) => !isWatch(r)).length;
    await vi.waitFor(() => expect(watches()).toBeGreaterThanOrEqual(4), { timeout: 15_000 });
    const before = polls();
    await vi.waitFor(() => expect(polls()).toBeGreaterThanOrEqual(before + 2), { timeout: 5000 });
    // neither loop's failure is reported again after the other's
    expect(onError.mock.calls.map(([e]) => e.message)).toEqual([
      'the server did not return JSON',
      'the server did not return an event stream',
    ]);
  }, 30_000);

  it("does not count the fallback polling's successes as the stream's recovery", async () => {
    shortestWaits();
    const realm = await setup();
    const warn = vi.spyOn(console, 'warn').mockImplementation(() => {});
    const info = vi.spyOn(console, 'info').mockImplementation(() => {});
    cleanup.push(() => {
      warn.mockRestore();
      info.mockRestore();
    });
    const client = new ServerClient({ address: realm.address, path: '/', pollingInterval: 20 });
    cleanup.push(() => client.stop());
    await client.start();
    await vi.waitFor(() => expect(realm.streams.size).toBe(1), { timeout: 5000 });

    // an outage: the stream and the polling that joins it both fail
    const down = '{"errors":["down"]}';
    realm.intercept((_req, res) => answer(res, 503, down));
    realm.dropStreams();
    const polls = () => realm.requests.filter((r) => !isWatch(r)).length;
    const before = polls();
    await vi.waitFor(() => expect(polls()).toBeGreaterThanOrEqual(before + 2), { timeout: 10_000 });

    // requests work again, streams still do not: the polls keep the data current
    realm.intercept((req, res) => isWatch(req) && answer(res, 503, down));
    const recovering = polls();
    await vi.waitFor(() => expect(polls()).toBeGreaterThanOrEqual(recovering + 3), { timeout: 10_000 });
    // the stream is still down: no recovery noted, and its failure not reported again
    expect(info).not.toHaveBeenCalled();
    expect(warn.mock.calls.filter(([, m]) => m === 'down')).toHaveLength(1);

    // once the stream delivers, refreshing works again
    realm.intercept(undefined);
    await vi.waitFor(() => expect(info).toHaveBeenCalledWith('[realm] recovered: refreshing works again'), {
      timeout: 10_000,
    });
  }, 30_000);

  it('waits as long as a 503 asks before reconnecting the stream', async () => {
    const realm = await setup();
    realm.intercept((req, res) => isWatch(req) && answer(res, 503, '{"errors":["busy"]}', { 'Retry-After': '2' }));
    const client = new ServerClient({ address: realm.address, path: '/', onError: () => {} });
    cleanup.push(() => client.stop());
    await client.start();
    await vi.waitFor(() => expect(realm.requests.filter(isWatch)).toHaveLength(2), { timeout: 5000 });
    const [first, second] = realm.requests.filter(isWatch);
    // without Retry-After, the first retry comes within a second
    expect(defined(second).at - defined(first).at).toBeGreaterThanOrEqual(1900);
  });

  it('keeps the stream open, and the last values, when an event cannot be used', async () => {
    const realm = await setup();
    const onError = errorSpy();
    const client = new ServerClient({ address: realm.address, path: '/', onError });
    cleanup.push(() => client.stop());
    await client.start();
    await vi.waitFor(() => expect(realm.streams.size).toBe(1));

    realm.write('event: chamber\ndata: <html>down for maintenance</html>\n\n');
    realm.write('event: chamber\ndata: {"rules":null}\n\n');
    await vi.waitFor(() => expect(onError).toHaveBeenCalledTimes(2));
    expect(onError.mock.calls.map(([e]) => e.message)).toEqual([
      'the server sent an event that is not JSON',
      'the server did not return a chamber',
    ]);
    expect(client.bool('beta', {}, true)).toBe(false);

    realm.publish(betaOn);
    await vi.waitFor(() => expect(client.bool('beta', {}, false)).toBe(true));
    expect(realm.requests.filter(isWatch)).toHaveLength(1);
  });

  it('backs off a stream that sends only events it cannot use', async () => {
    shortestWaits();
    const realm = await setup();
    realm.intercept((req, res) => {
      if (!isWatch(req)) return false;
      res.writeHead(200, { 'Content-Type': 'text/event-stream' });
      res.end('event: chamber\ndata: not json\n\n');
      return true;
    });
    const client = new ServerClient({ address: realm.address, path: '/', onError: () => {} });
    cleanup.push(() => client.stop());
    await client.start();
    await vi.waitFor(() => expect(realm.requests.filter(isWatch)).toHaveLength(3), { timeout: 5000 });
    const [a, b, c] = realm.requests.filter(isWatch).map((r) => r.at);
    // the wait doubled: the events did not reset the backoff
    expect(defined(c) - defined(b)).toBeGreaterThan(1.5 * (defined(b) - defined(a)));
  });

  it('closes a watch response that is not an event stream', async () => {
    const realm = await setup();
    let open = 0;
    realm.intercept((req, res) => {
      if (!isWatch(req)) return false;
      // something else, which never finishes
      open++;
      res.on('close', () => open--);
      res.writeHead(200, { 'Content-Type': 'application/json' });
      res.write('{"data":');
      return true;
    });
    const onError = errorSpy();
    // the answer is read until the request timeout, as a server that does
    // not stream may be answering with the chamber
    const client = new ServerClient({ address: realm.address, path: '/', requestTimeout: 200, onError });
    cleanup.push(() => client.stop());
    await client.start();
    await vi.waitFor(() => expect(realm.requests.filter(isWatch)).toHaveLength(2), { timeout: 3000 });
    await vi.waitFor(() => expect(open).toBe(0));
    expect(onError).toHaveBeenCalledWith(expect.objectContaining({ message: 'the server did not return an event stream' }));
  });

  it('closes a stream whose body is not a web stream, as node-fetch answers', async () => {
    const watches: AbortSignal[] = [];
    const onError = errorSpy();
    const client = new ServerClient({
      address: 'http://realm.test',
      path: '/',
      onError,
      fetch: fetchFrom((url, init) => {
        if (!url.searchParams.has('watch')) return Response.json({ data: betaOn });
        watches.push(defined(init?.signal ?? undefined));
        const res = new Response(null, { headers: { 'Content-Type': 'text/event-stream' } });
        return Object.defineProperty(res, 'body', { value: { pipe: () => {} } });
      }),
    });
    cleanup.push(() => client.stop());
    await client.start();
    await vi.waitFor(() => expect(onError).toHaveBeenCalled());
    expect(onError).toHaveBeenCalledWith(expect.objectContaining({ message: 'the server did not return an event stream' }));
    await vi.waitFor(() => expect(watches[0]?.aborted).toBe(true));
  });

  it('reports a failure that repeats once, until a refresh succeeds', async () => {
    const realm = await setup();
    const onError = errorSpy();
    const client = new ServerClient({ address: realm.address, path: '/', streaming: false, pollingInterval: 10, onError });
    cleanup.push(() => client.stop());
    await client.start();
    const failures = () => onError.mock.calls.map(([e]) => (e as RealmError).status);
    const retried = async () => {
      const seen = realm.requests.length;
      await vi.waitFor(() => expect(realm.requests.length).toBeGreaterThan(seen + 3));
    };

    realm.setStatus(500);
    await retried();
    expect(failures()).toEqual([500]);

    realm.setStatus(503);
    await retried();
    expect(failures()).toEqual([500, 503]);

    realm.setStatus(200);
    realm.publish(betaOn);
    await vi.waitFor(() => expect(client.bool('beta', {}, false)).toBe(true));
    realm.setStatus(503);
    await retried();
    expect(failures()).toEqual([500, 503, 503]);
  });

  it('warns once by default, and notes the recovery', async () => {
    const warn = vi.spyOn(console, 'warn').mockImplementation(() => {});
    const info = vi.spyOn(console, 'info').mockImplementation(() => {});
    cleanup.push(() => warn.mockRestore());
    cleanup.push(() => info.mockRestore());
    const realm = await setup();
    const client = new ServerClient({ address: realm.address, path: '/', streaming: false, pollingInterval: 10 });
    cleanup.push(() => client.stop());
    await client.start();

    realm.setStatus(500);
    const seen = realm.requests.length;
    await vi.waitFor(() => expect(realm.requests.length).toBeGreaterThan(seen + 3));
    expect(warn.mock.calls).toEqual([['[realm]', 'not allowed']]);
    expect(info).not.toHaveBeenCalled();

    realm.setStatus(200);
    await vi.waitFor(() => expect(info).toHaveBeenCalledWith('[realm] recovered: refreshing works again'));
    expect(warn).toHaveBeenCalledTimes(1);
  });

  it('notes the recovery of a server that does not stream, and warns of its next outage', async () => {
    const warn = vi.spyOn(console, 'warn').mockImplementation(() => {});
    const info = vi.spyOn(console, 'info').mockImplementation(() => {});
    cleanup.push(() => {
      warn.mockRestore();
      info.mockRestore();
    });
    const realm = await setup();
    realm.publish(betaOn);
    // a server that predates streaming answers a watch with the chamber
    realm.intercept((req, res) => isWatch(req) && answer(res, 200, JSON.stringify({ data: betaOn })));
    const client = new ServerClient({ address: realm.address, path: '/', pollingInterval: 10 });
    cleanup.push(() => client.stop());
    await client.start();
    await vi.waitFor(() => expect(realm.requests.filter((r) => !isWatch(r)).length).toBeGreaterThan(1));

    realm.setStatus(500);
    await vi.waitFor(() => expect(warn).toHaveBeenCalledTimes(1));
    realm.setStatus(200);
    await vi.waitFor(() => expect(info).toHaveBeenCalledWith('[realm] recovered: refreshing works again'));
    realm.setStatus(500);
    await vi.waitFor(() => expect(warn).toHaveBeenCalledTimes(2));
    expect(warn.mock.calls).toEqual([
      ['[realm]', 'not allowed'],
      ['[realm]', 'not allowed'],
    ]);
  });

  it.each([0, -1, Number.NaN])('polls on the default interval for one that is not positive (%s)', async (pollingInterval) => {
    fakeClock();
    const realm = memoryRealm();
    const client = new ServerClient({ address: 'http://realm.test', path: '/', fetch: realm.fetch, streaming: false, pollingInterval });
    cleanup.push(() => client.stop());
    await client.start();
    // 15 minutes, give or take a tenth
    await vi.advanceTimersByTimeAsync(13 * 60_000);
    expect(realm.count('read')).toBe(1);
    await vi.advanceTimersByTimeAsync(4 * 60_000);
    expect(realm.count('read')).toBe(2);
  });
});

describe('BrowserClient identify', () => {
  it('keeps the values of the same context written another way', async () => {
    const realm = await setup();
    const client = new BrowserClient({
      address: realm.address,
      path: '/prod/web/',
      streaming: false,
      context: { key: 'u1', attributes: { plan: 'pro', region: 'eu' } },
    });
    cleanup.push(() => client.stop());
    await client.start();
    const requests = realm.requests.length;
    await client.identify({ attributes: { region: 'eu', plan: 'pro' }, key: 'u1' });
    expect(client.isReady()).toBe(true);
    expect(realm.requests.length).toBe(requests);
    expect(client.contextKey()).toBe(contextKeyOf({ key: 'u1', attributes: { plan: 'pro', region: 'eu' } }));

    await client.identify({ key: 'u2' });
    expect(realm.requests.length).toBeGreaterThan(requests);
  });

  it('reads a missing context as an empty one', async () => {
    const realm = await setup();
    const client = new BrowserClient({ address: realm.address, context: { key: 'u1' }, streaming: false });
    cleanup.push(() => client.stop());
    await client.start();
    await client.identify(undefined as unknown as EvaluationContext);
    expect(JSON.parse(defined(realm.requests.at(-1)).body)).toEqual({});
  });
});

describe('contexts from JavaScript', () => {
  // as a JavaScript caller might pass it, with values that are not strings
  const context = (key: unknown, attributes: Record<string, unknown>) => ({ key, attributes }) as unknown as EvaluationContext;

  it('match number and boolean attributes as strings, ignoring other values', async () => {
    const realm = await setup();
    realm.publish({
      rules: {
        beta: {
          type: 'boolean',
          value: false,
          targeting: [
            {
              value: true,
              clauses: [
                { attribute: 'key', op: 'in', values: ['42'] },
                { attribute: 'build', op: 'startsWith', values: ['12'] },
                { attribute: 'paid', op: 'in', values: ['true'] },
              ],
            },
          ],
        },
      },
    });
    const attributes = { paid: true } as unknown as Record<string, string>;
    const client = new ServerClient({ address: realm.address, path: '/', streaming: false, attributes });
    cleanup.push(() => client.stop());
    await client.start();
    expect(client.bool('beta', context(42, { build: 123 }), false)).toBe(true);
    expect(client.bool('beta', context(42, { build: { major: 12 } }), false)).toBe(false);
    expect(client.allFlags(context(42, { build: 123, paid: false }))).toEqual({ beta: { type: 'boolean', value: false } });
  });

  it('are sent to the server with number and boolean values as strings', async () => {
    const realm = await setup();
    const ctx = context(42, { build: 123, paid: true, plan: 'pro', tags: ['a'], owner: null });
    const client = new BrowserClient({ address: realm.address, context: ctx, streaming: false });
    cleanup.push(() => client.stop());
    await client.start();
    expect(JSON.parse(defined(realm.requests[0]).body)).toEqual({ key: '42', attributes: { build: '123', paid: 'true', plan: 'pro' } });
    // still the context as given, to compare with
    expect(client.contextKey()).toBe(contextKeyOf(ctx));
  });
});

describe('json', () => {
  const quota = { rules: { quota: { type: 'custom', value: { max: 3, tiers: ['a'] } } } };

  it('returns a copy from a ServerClient', async () => {
    const realm = await setup();
    realm.publish(quota);
    const client = new ServerClient({ address: realm.address, path: '/', streaming: false });
    cleanup.push(() => client.stop());
    await client.start();
    const value = client.json('quota', undefined, { max: 0, tiers: [] as string[] });
    value.max = 99;
    value.tiers.push('b');
    (defined(client.allFlags().quota).value as { max: number }).max = 98;
    expect(client.json('quota', undefined, {})).toEqual({ max: 3, tiers: ['a'] });
    const fallback = { max: 0 };
    expect(client.json('missing', undefined, fallback)).toBe(fallback);
  });

  it('returns a copy from a BrowserClient', async () => {
    const realm = await setup();
    realm.publish(quota);
    const client = new BrowserClient({ address: realm.address, streaming: false });
    cleanup.push(() => client.stop());
    await client.start();
    const value = client.json('quota', { max: 0, tiers: [] as string[] });
    value.max = 99;
    value.tiers.push('b');
    expect(client.json('quota', {})).toEqual({ max: 3, tiers: ['a'] });
    expect(client.allFlags().quota?.value).toEqual({ max: 3, tiers: ['a'] });
  });
});

describe('start', () => {
  it('reports ServerClient readiness, and a later start reflects the current state', async () => {
    const realm = await setup();
    realm.setStatus(503);
    const client = new ServerClient({ address: realm.address, path: '/', streaming: false, pollingInterval: 10, onError: () => {} });
    cleanup.push(() => client.stop());
    expect(client.isReady()).toBe(false);
    await expect(client.start()).rejects.toMatchObject({ status: 503 });
    expect(client.isReady()).toBe(false);

    // still failing, now for another reason
    realm.setStatus(500);
    await vi.waitFor(() => expect(client.start()).rejects.toMatchObject({ status: 500 }));

    realm.setStatus(200);
    await vi.waitFor(() => expect(client.isReady()).toBe(true));
    await expect(client.start()).resolves.toBeUndefined();
    client.stop();
    expect(client.isReady()).toBe(true);
  });

  it('resolves a later BrowserClient start once an evaluation has arrived', async () => {
    const realm = await setup();
    realm.setStatus(503);
    const client = new BrowserClient({ address: realm.address, streaming: false, pollingInterval: 10, onError: () => {} });
    cleanup.push(() => client.stop());
    await expect(client.start()).rejects.toMatchObject({ status: 503 });
    await expect(client.start()).rejects.toMatchObject({ status: 503 });

    realm.setStatus(200);
    await vi.waitFor(() => expect(client.isReady()).toBe(true));
    await expect(client.start()).resolves.toBeUndefined();
  });
});
