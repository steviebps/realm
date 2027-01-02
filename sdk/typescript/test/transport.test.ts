import { afterEach, describe, expect, it, vi } from 'vitest';
import {
  Backoff,
  jitter,
  limits,
  NotSubtreeError,
  parseRevision,
  pollingInterval,
  RealmError,
  Transport,
} from '../src/transport.js';
import { defined } from './defined.js';
import { fakeRealm, fetchFrom } from './fake-realm.js';

let cleanup: (() => unknown)[] = [];
afterEach(async () => {
  for (const fn of cleanup.reverse()) await fn();
  cleanup = [];
});

// random makes Math.random return each of values in turn, then the last.
function random(...values: number[]) {
  const spy = vi.spyOn(Math, 'random');
  for (const v of values) spy.mockReturnValueOnce(v);
  spy.mockReturnValue(defined(values.at(-1)));
  cleanup.push(() => spy.mockRestore());
}

const seconds = (ms: number) => ms / 1000;

describe('Backoff', () => {
  it('doubles from a second up to 30 seconds, each delay a random value in [d/2, d)', () => {
    const steps = [1, 2, 4, 8, 16, 30, 30, 30];
    random(0);
    const shortest = new Backoff();
    expect(steps.map(() => seconds(shortest.next(new Error('down'))))).toEqual(steps.map((d) => d / 2));
    random(0.999);
    const longest = new Backoff();
    for (const d of steps) {
      const delay = seconds(longest.next(new Error('down')));
      expect(delay).toBeGreaterThan(d * 0.99);
      expect(delay).toBeLessThan(d);
    }
  });

  it('backs off from a minute up to five after a refusal, a missing chamber, or a server without subtrees', () => {
    random(0);
    const refusals = [401, 403, 404].map((status) => new RealmError('refused', status));
    for (const refused of [...refusals, new NotSubtreeError('not a subtree')]) {
      const backoff = new Backoff();
      const delays = Array.from({ length: 5 }, () => seconds(backoff.next(refused)));
      expect(delays).toEqual([30, 60, 120, 150, 150]);
      // other failures back off on their own step, from a second
      expect(seconds(backoff.next(new RealmError('unavailable', 503)))).toBe(0.5);
      // and a success starts both over
      expect(seconds(backoff.next(refused))).toBe(150);
      backoff.reset();
      expect(seconds(backoff.next(refused))).toBe(30);
    }
  });

  it('waits at least as long as Retry-After asks, and at most cap otherwise', () => {
    random(0);
    expect(new Backoff().next(new RealmError('busy', 503, 5_000))).toBe(5_000);
    expect(new Backoff().next(new RealmError('busy', 503, 5_000), 100)).toBe(5_000);
    expect(new Backoff().next(new Error('down'), 100)).toBe(50);
    // a refusal's wait is not capped
    expect(new Backoff().next(new RealmError('refused', 403), 100)).toBe(30_000);
  });
});

describe('jitter', () => {
  it('spreads an interval by up to a tenth either way', () => {
    random(0, 0.5, 0.999);
    expect(jitter(1_000)).toBe(900);
    expect(jitter(1_000)).toBe(1_000);
    expect(jitter(1_000)).toBeCloseTo(1_099.8);
  });
});

describe('pollingInterval', () => {
  it('raises an interval under a second to a second, as the Go SDK does', () => {
    const lowered = limits.minPollingInterval;
    limits.minPollingInterval = 1_000;
    cleanup.push(() => (limits.minPollingInterval = lowered));
    expect([1, 999, 1_000, 60_000, 0].map((i) => pollingInterval(i, 5_000))).toEqual([1_000, 1_000, 1_000, 60_000, 5_000]);
  });

  it('replaces an interval that is not positive with the default', () => {
    expect([20, 0, -1, Number.NaN, undefined].map((i) => pollingInterval(i, 5_000))).toEqual([20, 5_000, 5_000, 5_000, 5_000]);
  });
});

describe('parseRevision', () => {
  it('accepts positive integers JavaScript represents exactly', () => {
    expect(parseRevision('42')).toBe(42);
    expect(parseRevision(' 7 ')).toBe(7);
    expect(parseRevision(String(Number.MAX_SAFE_INTEGER))).toBe(Number.MAX_SAFE_INTEGER);
    for (const v of [undefined, null, '', '0', '-1', '1.5', '1e3', 'abc', '18446744073709551615']) {
      expect(parseRevision(v)).toBeUndefined();
    }
  });
});

describe('Transport.request', () => {
  it.each([
    ['seconds', '2', 2_000],
    ['a date', new Date(Date.now() + 60_000).toUTCString(), 60_000],
    ['too long a wait', '86400', 5 * 60_000],
    ['nonsense', 'soon', undefined],
  ])('reads Retry-After given as %s', async (_name, header, want) => {
    const realm = await fakeRealm();
    cleanup.push(realm.close);
    realm.intercept((_req, res) => {
      res.writeHead(503, { 'Content-Type': 'application/json', 'Retry-After': header });
      res.end('{"errors":["busy"]}');
      return true;
    });
    const err = await new Transport({ address: realm.address }).request('chambers', { method: 'GET' }).catch((e: unknown) => e);
    expect(err).toBeInstanceOf(RealmError);
    const retryAfter = (err as RealmError).retryAfter;
    if (want === undefined) expect(retryAfter).toBeUndefined();
    else expect(retryAfter).toBeGreaterThan(want - 2_000); // a date has whole seconds
    if (want !== undefined) expect(retryAfter).toBeLessThanOrEqual(want);
  });

  const response = '{"data":"ü"}'; // thirteen bytes
  const request = (res: Response, maxBytes: number, answered?: (signal: AbortSignal) => void) =>
    new Transport({
      address: 'http://realm.test',
      fetch: fetchFrom((_url, init) => {
        answered?.(defined(init?.signal ?? undefined));
        return res;
      }),
    }).request(
      'chambers',
      { method: 'GET' },
      undefined,
      '',
      maxBytes,
    );

  it('refuses a response larger than maxBytes, without reading the rest', async () => {
    await expect(request(new Response(response), 13)).resolves.toMatchObject({ data: 'ü' });

    let signal: AbortSignal | undefined;
    const endless = new ReadableStream<Uint8Array>({
      pull: (c) => c.enqueue(new TextEncoder().encode('{"data":')),
    });
    await expect(request(new Response(endless), 12, (s) => (signal = s))).rejects.toThrow('the response is larger than 12 bytes');
    expect(signal?.aborted).toBe(true);
  });

  it.each([
    ['has no body', undefined],
    ['is not a web stream', { pipe: () => {} }],
  ])('bounds the response of a fetch whose body %s', async (_name, value) => {
    const whole = () => Object.defineProperty(new Response(response), 'body', { value });
    await expect(request(whole(), 13)).resolves.toMatchObject({ data: 'ü' });
    await expect(request(whole(), 12)).rejects.toThrow('the response is larger than 12 bytes');
  });

  it('reports an error response too large to read by its status', async () => {
    const res = new Response(JSON.stringify({ errors: ['x'.repeat(65 * 1024)] }), { status: 503, statusText: 'Unavailable' });
    await expect(request(res, 1024)).rejects.toMatchObject({ status: 503, message: '503 Unavailable' });
  });

  it('sets the configured User-Agent unless the request sets its own', async () => {
    const seen: (string | null)[] = [];
    const fetch = fetchFrom((_url, init) => {
      seen.push(new Headers(init?.headers).get('User-Agent'));
      return new Response('{"data":{}}');
    });
    const named = new Transport({ address: 'https://realm.example.com', fetch }, { userAgent: 'realm-ts/1.2.3' });
    await named.request('chambers', { method: 'GET' });
    await named.request('chambers', { method: 'GET', headers: { 'User-Agent': 'custom/1' } });
    const unnamed = new Transport({ address: 'https://realm.example.com', fetch });
    await unnamed.request('chambers', { method: 'GET' });
    expect(seen).toEqual(['realm-ts/1.2.3', 'custom/1', null]);
  });

  it.each([
    ['http://realm.example.com', 'key', true],
    ['http://10.0.0.5:8080', 'key', true],
    ['http://[::ffff:128.0.0.1]:8080', 'key', true],
    ['https://realm.example.com', 'key', false],
    ['http://localhost:8080', 'key', false],
    ['http://realm.localhost', 'key', false],
    ['http://127.0.0.1:8080', 'key', false],
    ['http://127.0.0.2:8080', 'key', false],
    ['http://[::1]:8080', 'key', false],
    ['http://[::ffff:127.0.0.1]:8080', 'key', false],
    ['http://realm.example.com', undefined, false],
  ])('warns once for plain HTTP API keys (%s, token=%s)', async (address, token, warn) => {
    const errors: Error[] = [];
    const auths: (string | null)[] = [];
    const transport = new Transport({
      address,
      token,
      onError: (e) => errors.push(e),
      fetch: fetchFrom((_url, init) => {
        auths.push(new Headers(init?.headers).get('Authorization'));
        return new Response('{"data":{}}');
      }),
    });
    await transport.request('chambers', { method: 'GET' });
    await transport.request('chambers', { method: 'GET' });
    expect(auths).toEqual(token ? [`Bearer ${token}`, `Bearer ${token}`] : [null, null]);
    expect(errors.filter((e) => e.message.includes('plain http'))).toHaveLength(warn ? 1 : 0);
  });

  it('does not warn when the request provides its own Authorization header', async () => {
    const errors: Error[] = [];
    const auths: (string | null)[] = [];
    const transport = new Transport({
      address: 'http://realm.example.com',
      token: 'key',
      onError: (e) => errors.push(e),
      fetch: fetchFrom((_url, init) => {
        auths.push(new Headers(init?.headers).get('Authorization'));
        return new Response('{"data":{}}');
      }),
    });
    await transport.request('chambers', { method: 'GET', headers: { Authorization: 'Bearer other' } });
    expect(auths).toEqual(['Bearer other']);
    expect(errors).toEqual([]);
  });

  it('logs the plain HTTP API key warning via console.warn by default', async () => {
    const warn = vi.spyOn(console, 'warn').mockImplementation(() => {});
    cleanup.push(() => warn.mockRestore());
    const transport = new Transport({
      address: 'http://realm.example.com',
      token: 'key',
      fetch: fetchFrom(() => new Response('{"data":{}}')),
    });
    await transport.request('chambers', { method: 'GET' });
    expect(warn).toHaveBeenCalledTimes(1);
    expect(warn.mock.calls[0]?.[1]).toContain('plain http');
  });
});
