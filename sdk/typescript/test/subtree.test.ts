import { readFileSync } from 'node:fs';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { RealmError, ServerClient, type EvaluationContext } from '../src/index.js';
import { Subtree, type View } from '../src/subtree.js';
import { endsStream, limits, NotSubtreeError } from '../src/transport.js';
import { parseTemplate } from '../src/template.js';
import { defined } from './defined.js';
import { errorSpy, fetchFrom } from './fake-realm.js';

// The cases the Go SDK runs too (see docs/design/subtree.md).
const conformance = JSON.parse(readFileSync(new URL('../../conformance/subtree.json', import.meta.url), 'utf8')) as {
  cases: {
    name: string;
    template: string;
    root: string;
    paths: string[];
    key?: string;
    attributes?: Record<string, string>;
    defaults?: Record<string, string>;
    expect: string | null;
  }[];
  invalidTemplates: string[];
};

/** An event a stream sends or, with read, a poll that arrives while it is open. */
type StreamCaseEvent =
  | { read?: undefined; event: string; id?: string; data: unknown }
  | { read: unknown[]; position?: string };

// How a stream's events change the views held; the Go SDK runs these too
// (pkg/stream_conformance_test.go).
const streamCases = JSON.parse(readFileSync(new URL('../../conformance/stream.json', import.meta.url), 'utf8')) as {
  cases: {
    name: string;
    held: unknown[];
    position?: string;
    events?: StreamCaseEvent[];
    streams?: { since?: string; events: StreamCaseEvent[]; closes?: boolean }[];
    views: Record<string, string>;
    revisions?: Record<string, number>;
  }[];
};

let cleanup: (() => unknown)[] = [];
afterEach(async () => {
  for (const fn of cleanup.reverse()) await fn();
  cleanup = [];
});

// shortestWaits makes every backoff and jitter take its shortest value, so
// tests that wait for reconnects are quick.
function shortestWaits() {
  const random = vi.spyOn(Math, 'random').mockReturnValue(0);
  cleanup.push(() => random.mockRestore());
}

/** A subtree entry, as a read or a chamber event carries it. */
interface Entry {
  path: string;
  rules?: Record<string, unknown>;
  error?: string;
  revision?: number;
}

// view returns the entry of a view at path whose flag "where" is path, and
// whose flag "beta" is beta.
function view(path: string, revision?: number, beta = false): Entry {
  return {
    path,
    rules: { where: { type: 'string', value: path }, beta: { type: 'boolean', value: beta } },
    ...(revision === undefined ? {} : { revision }),
  };
}

/** An open event stream of the fake server. */
interface Stream {
  send(event: string, data: unknown, id?: number): void;
  /** Sends a chamber event for entry, with its revision as the event's id. */
  chamber(entry: Entry): void;
  /** Sends a snapshot: a chamber event for each entry, then synced. */
  snapshot(entries: Entry[]): void;
  /** Settles once the client has handled everything sent. */
  handled(): Promise<void>;
  /** Ends the stream, as a server does at a stream's maximum lifetime. */
  end(): void;
}

// fakeRealm returns a fetch that answers subtree reads with read() (an
// envelope's data, or a Response) and opens an event stream for each watch,
// which the test writes to.
function fakeRealm(read: () => unknown = () => ({ chambers: [] })) {
  const requests: string[] = [];
  const streams: Stream[] = [];
  const encoder = new TextEncoder();
  const state = { read };
  const fetch = fetchFrom((url, init) => {
    requests.push(url.pathname + url.search);
    if (url.searchParams.get('watch') !== 'true') {
      const answer = state.read();
      return answer instanceof Response ? answer : Response.json({ data: answer });
    }
    let controller!: ReadableStreamDefaultController<Uint8Array>;
    let open = true;
    // Whether the client waits for more, having read everything sent.
    let reading = false;
    const body = new ReadableStream<Uint8Array>(
      {
        start: (c) => {
          controller = c;
        },
        pull: () => {
          reading = true;
        },
        cancel: () => {
          open = false;
        },
      },
      // without a buffer to fill, pull is called only for a read that finds
      // nothing to return
      { highWaterMark: 0 },
    );
    const write = (text: string) => {
      if (!open) return;
      reading = false;
      controller.enqueue(encoder.encode(text));
    };
    init?.signal?.addEventListener('abort', () => {
      if (open) controller.error(defined(init.signal).reason);
      open = false;
    });
    const stream: Stream = {
      send: (event, data, id) =>
        write(`event: ${event}\n${id === undefined ? '' : `id: ${id}\n`}data: ${typeof data === 'string' ? data : JSON.stringify(data)}\n\n`),
      chamber({ revision, ...entry }) {
        this.send('chamber', entry, revision);
      },
      snapshot(entries) {
        for (const entry of entries) this.chamber(entry);
        this.send('synced', { chambers: entries.length });
      },
      handled: () => vi.waitFor(() => expect(reading).toBe(true)),
      end() {
        if (open) controller.close();
        open = false;
      },
    };
    streams.push(stream);
    return new Response(body, { headers: { 'Content-Type': 'text/event-stream' } });
  });
  return {
    fetch,
    requests,
    streams,
    /** The newest stream. */
    stream: () => defined(streams.at(-1)),
    setRead: (next: () => unknown) => (state.read = next),
  };
}

const template = '/prod/tenants/{tenantId}/{locationId}/';
const ctx = (tenantId?: string, locationId?: string): EvaluationContext => ({
  attributes: { ...(tenantId ? { tenantId } : {}), ...(locationId ? { locationId } : {}) },
});

function client(fetch: typeof globalThis.fetch, options: { streaming?: boolean; onError?: (e: Error) => void } = {}) {
  const c = new ServerClient({
    address: 'http://realm.test',
    pathTemplate: template,
    streaming: options.streaming ?? false,
    pollingInterval: 20,
    onError: options.onError ?? (() => {}),
    fetch,
  });
  cleanup.push(() => c.stop());
  return c;
}

describe('initialState with a path template', () => {
  it('resolves the chamber without process-wide attributes, as the browser evaluates', async () => {
    const realm = fakeRealm(() => ({
      chambers: [view('/prod/tenants/', 3), view('/prod/tenants/t1/', 4, true)],
    }));
    const c = new ServerClient({
      address: 'http://realm.test',
      pathTemplate: template,
      attributes: { tenantId: 't1' },
      streaming: false,
      fetch: realm.fetch,
    });
    cleanup.push(() => c.stop());
    await c.start();
    expect(c.bool('beta', {}, false)).toBe(true);
    expect(c.initialState({})).toEqual({
      context: {},
      flags: { where: { type: 'string', value: '/prod/tenants/' }, beta: { type: 'boolean', value: false } },
      path: '/prod/tenants/',
      revision: 3,
    });
    const t1 = c.initialState(ctx('t1'));
    expect(t1.flags?.beta).toEqual({ type: 'boolean', value: true });
    expect(t1.path).toBe('/prod/tenants/t1/');
    expect(t1.revision).toBe(4);
  });
});

describe('subtree conformance', () => {
  describe.each(conformance.cases.map((c) => [c.name, c] as const))('%s', (_name, c) => {
    it('resolves', async () => {
      const realm = fakeRealm(() => ({ chambers: c.paths.map((p) => view(p)) }));
      const client = new ServerClient({
        address: 'http://realm.test',
        pathTemplate: c.template,
        attributes: c.defaults,
        streaming: false,
        fetch: realm.fetch,
      });
      cleanup.push(() => client.stop());
      expect(parseTemplate(c.template).root).toBe(c.root);
      // a read without the root's view is refused, as in Go
      if (c.paths.includes(c.root)) await client.start();
      else await expect(client.start()).rejects.toThrow(NotSubtreeError);
      expect(realm.requests[0]).toBe(`/v1/chambers${c.root}?subtree=true`);

      const context: EvaluationContext = { key: c.key, attributes: c.attributes };
      expect(client.chamberPath(context)).toBe(c.expect ?? undefined);
      expect(client.string('where', context, 'none')).toBe(c.expect ?? 'none');
    });
  });

  it.each(conformance.invalidTemplates)('refuses the template %j', (t) => {
    expect(() => new ServerClient({ address: 'http://realm.test', pathTemplate: t })).toThrow(TypeError);
  });

  it('refuses a template with a path', () => {
    expect(() => new ServerClient({ address: 'http://realm.test', path: '/prod/', pathTemplate: template })).toThrow(
      'the path and pathTemplate options cannot be combined',
    );
  });

  it('refuses "." and ".." segments', () => {
    expect(() => parseTemplate('/prod/../{tenantId}/')).toThrow(TypeError);
    expect(() => parseTemplate('/prod/./{tenantId}/')).toThrow(TypeError);
    expect(parseTemplate('/prod/v1.2/{tenant.id}/')).toEqual({ root: '/prod/v1.2/', segments: [{ attribute: 'tenant.id' }] });
  });
});

describe('ServerClient with a path template', () => {
  it('starts empty', () => {
    const c = client(fakeRealm().fetch);
    expect(c.isReady()).toBe(false);
    expect(c.chamberPath(ctx('t-1'))).toBeUndefined();
    expect(c.revision(ctx('t-1'))).toBeUndefined();
    expect(c.bool('beta', ctx('t-1'), true)).toBe(true);
    expect(c.allFlags(ctx('t-1'))).toEqual({});
  });

  it('polls the subtree and evaluates each context against its chamber', async () => {
    let chambers = [view('/prod/tenants/', 3), view('/prod/tenants/t-1/', 5, true), view('/prod/tenants/t-1/loc-1/', 7)];
    const realm = fakeRealm(() => ({ chambers }));
    const c = client(realm.fetch);
    const changed = vi.fn();
    c.subscribe(changed);
    await c.start();

    expect(c.isReady()).toBe(true);
    expect(changed).toHaveBeenCalledTimes(1);
    expect(c.bool('beta', ctx('t-1'), false)).toBe(true);
    expect(c.bool('beta', ctx('t-1', 'loc-1'), true)).toBe(false);
    expect(c.bool('beta', ctx('t-2'), true)).toBe(false);
    expect(c.revision(ctx('t-1', 'loc-1'))).toBe(7);
    expect(c.revision(ctx('t-1', 'loc-2'))).toBe(5);
    expect(c.revision()).toBe(3);
    expect(c.chamberPath()).toBe('/prod/tenants/');
    expect(c.allFlags(ctx('t-1', 'loc-1'))).toEqual({
      where: { type: 'string', value: '/prod/tenants/t-1/loc-1/' },
      beta: { type: 'boolean', value: false },
    });

    // unchanged polls notify no one
    const polls = realm.requests.length;
    await vi.waitFor(() => expect(realm.requests.length).toBeGreaterThan(polls + 1));
    expect(changed).toHaveBeenCalledTimes(1);

    // a poll that drops a chamber and changes another notifies once
    chambers = [view('/prod/tenants/', 3), view('/prod/tenants/t-1/', 6, false)];
    await vi.waitFor(() => expect(c.chamberPath(ctx('t-1', 'loc-1'))).toBe('/prod/tenants/t-1/'));
    expect(c.bool('beta', ctx('t-1'), true)).toBe(false);
    expect(c.revision(ctx('t-1'))).toBe(6);
    expect(changed).toHaveBeenCalledTimes(2);
    expect(realm.requests.every((r) => r === '/v1/chambers/prod/tenants/?subtree=true')).toBe(true);
  });

  it('pins the chamber a context resolves to, resolving the template once', async () => {
    let chambers = [view('/prod/tenants/', 3), view('/prod/tenants/t-1/', 5, true)];
    const realm = fakeRealm(() => ({ chambers }));
    const c = client(realm.fetch);
    await c.start();
    const pinned = c.pin(ctx('t-1', 'loc-1'));
    expect(pinned.chamberPath()).toBe('/prod/tenants/t-1/');

    chambers = [...chambers, view('/prod/tenants/t-1/loc-1/', 7)];
    await vi.waitFor(() => expect(c.chamberPath(ctx('t-1', 'loc-1'))).toBe('/prod/tenants/t-1/loc-1/'));
    expect(pinned.chamberPath()).toBe('/prod/tenants/t-1/');
    expect(pinned.revision()).toBe(5);
    expect(pinned.bool('beta', false)).toBe(true);
    expect(pinned.string('where', 'none')).toBe('/prod/tenants/t-1/');
  });

    it('keeps the view held for a path the server could not build', async () => {
    let chambers: Entry[] = [view('/prod/tenants/'), { path: '/prod/tenants/t-1/', error: 'could not parse' }];
    const realm = fakeRealm(() => ({ chambers }));
    const c = client(realm.fetch);
    await c.start();
    // never built: its context falls back to the root
    expect(c.chamberPath(ctx('t-1'))).toBe('/prod/tenants/');

    chambers = [view('/prod/tenants/'), view('/prod/tenants/t-1/', 2, true)];
    await vi.waitFor(() => expect(c.bool('beta', ctx('t-1'), false)).toBe(true));
    chambers = [view('/prod/tenants/'), { path: '/prod/tenants/t-1/', error: 'could not parse' }];
    const polls = realm.requests.length;
    await vi.waitFor(() => expect(realm.requests.length).toBeGreaterThan(polls + 1));
    expect(c.bool('beta', ctx('t-1'), false)).toBe(true);
    expect(c.revision(ctx('t-1'))).toBe(2);
  });

  it('does not build a view whose rules hold a flag that cannot be read, keeping the one held', async () => {
    const bad = (path: string): Entry => ({
      path,
      rules: { ...view(path).rules, bad: { type: 'boolean', value: false, targeting: [{ value: true, rollout: { percentage: 150 } }] } },
    });
    let chambers: Entry[] = [view('/prod/tenants/'), bad('/prod/tenants/t-1/')];
    const realm = fakeRealm(() => ({ chambers }));
    const c = client(realm.fetch);
    await c.start();
    // never built: its context falls back to the root
    expect(c.chamberPath(ctx('t-1'))).toBe('/prod/tenants/');

    chambers = [view('/prod/tenants/'), view('/prod/tenants/t-1/', 2, true)];
    await vi.waitFor(() => expect(c.bool('beta', ctx('t-1'), false)).toBe(true));
    chambers = [view('/prod/tenants/'), bad('/prod/tenants/t-1/')];
    const polls = realm.requests.length;
    await vi.waitFor(() => expect(realm.requests.length).toBeGreaterThan(polls + 1));
    expect(c.bool('beta', ctx('t-1'), false)).toBe(true);
    expect(c.revision(ctx('t-1'))).toBe(2);

    // a root that cannot be read is not built either, and the read still applies
    chambers = [bad('/prod/tenants/'), view('/prod/tenants/t-2/')];
    await vi.waitFor(() => expect(c.chamberPath(ctx('t-2'))).toBe('/prod/tenants/t-2/'));
    expect(c.chamberPath(ctx('t-3'))).toBe('/prod/tenants/');
  });

  it('reports the views a read could not build, once until every view is built again', async () => {
    const bad: Entry = {
      path: '/prod/tenants/t-2/',
      rules: { bad: { type: 'boolean', value: false, targeting: [{ value: true, rollout: { percentage: 150 } }] } },
    };
    const broken: Entry = { path: '/prod/tenants/t-1/', error: 'could not parse' };
    let chambers: Entry[] = [view('/prod/tenants/'), broken, bad];
    const realm = fakeRealm(() => ({ chambers }));
    const onError = errorSpy();
    const c = client(realm.fetch, { onError });
    await c.start();
    expect(onError).toHaveBeenCalledTimes(1);
    expect(onError.mock.calls[0]?.[0]).toBeInstanceOf(RealmError);
    expect(onError.mock.calls[0]?.[0].message).toBe(
      'the chamber view of /prod/tenants/t-1/ and 1 more in the subtree was not built (the server could not build it: could not parse); keeping the last ones received for them',
    );

    // the same views again: not reported again
    let polls = realm.requests.length;
    await vi.waitFor(() => expect(realm.requests.length).toBeGreaterThan(polls + 1));
    expect(onError).toHaveBeenCalledTimes(1);

    // every view built, then one not again: reported again
    chambers = [view('/prod/tenants/')];
    polls = realm.requests.length;
    await vi.waitFor(() => expect(realm.requests.length).toBeGreaterThan(polls + 1));
    chambers = [view('/prod/tenants/'), bad];
    await vi.waitFor(() => expect(onError).toHaveBeenCalledTimes(2));
    expect(onError.mock.calls[1]?.[0].message).toMatch(
      /^the chamber view of \/prod\/tenants\/t-2\/ in the subtree was not built \(its rules cannot be read: flag "bad": .*rollout percentage 150/,
    );
  });

  it.each([
    ['a chamber', { rules: {} }, true],
    ['an entry without a path', { chambers: [{ path: '/prod/tenants/', rules: {} }, { rules: {} }] }, true],
    ['a subtree without its root', { chambers: [view('/prod/tenants/t-1/')] }, true],
    ['an empty subtree', { chambers: [] }, true],
  ])('refuses %s, keeping the last subtree', async (_name, answer, notSubtree) => {
    const refused = client(fakeRealm(() => answer).fetch, { onError: () => {} });
    const err = await refused.start().catch((e: unknown) => e);
    expect(err).toBeInstanceOf(RealmError);
    // a server that does not serve subtrees is retried after minutes, as in Go
    expect(err instanceof NotSubtreeError).toBe(notSubtree);
    expect(refused.isReady()).toBe(false);

    const realm = fakeRealm(() => ({ chambers: [view('/prod/tenants/')] }));
    const onError = errorSpy();
    const c = client(realm.fetch, { onError });
    await c.start();
    realm.setRead(() => answer);
    await vi.waitFor(() => expect(onError).toHaveBeenCalled(), { timeout: 3000 });
    expect(onError.mock.calls.at(-1)?.[0]).toBeInstanceOf(RealmError);
    expect(c.isReady()).toBe(true);
    expect(c.chamberPath(ctx('t-1'))).toBe('/prod/tenants/');
  });

  it('refuses a subtree read larger than its limit, which is not that of a chamber', async () => {
    const { maxSubtreeBytes } = limits;
    limits.maxSubtreeBytes = 100;
    cleanup.push(() => (limits.maxSubtreeBytes = maxSubtreeBytes));
    const refused = client(fakeRealm(() => ({ chambers: [view('/prod/tenants/'), view('/prod/tenants/t-1/')] })).fetch, {
      onError: () => {},
    });
    await expect(refused.start()).rejects.toThrow('the response is larger than 100 bytes');
  });

  it('reads a path that is not canonical as its canonical form, as the Go SDK does', async () => {
    const realm = fakeRealm(() => ({ chambers: [{ path: 'prod/tenants', rules: {} }, view('/prod//tenants/t-1')] }));
    const c = client(realm.fetch);
    await c.start();
    expect(c.chamberPath(ctx('t-1'))).toBe('/prod/tenants/t-1/');
    expect(c.chamberPath(ctx('t-2'))).toBe('/prod/tenants/');
  });

  it('refuses a body that ends early', async () => {
    const realm = fakeRealm(
      () => new Response('{"data":{"chambers":[{"path":"/prod/tenants/","rules":{}}', { headers: { 'Content-Type': 'application/json' } }),
    );
    const c = client(realm.fetch);
    await expect(c.start()).rejects.toThrow('the server did not return JSON');
    expect(c.isReady()).toBe(false);
  });

  it('watches the subtree: a snapshot up to synced, then each change', async () => {
    shortestWaits();
    const realm = fakeRealm(() => ({ chambers: [view('/prod/tenants/', 1)] }));
    const onError = errorSpy();
    const c = client(realm.fetch, { streaming: true, onError });
    const changed = vi.fn();
    c.subscribe(changed);
    await c.start();
    expect(changed).toHaveBeenCalledTimes(1);
    await vi.waitFor(() => expect(realm.streams).toHaveLength(1));
    expect(realm.requests).toEqual(['/v1/chambers/prod/tenants/?subtree=true', '/v1/chambers/prod/tenants/?subtree=true&watch=true']);

    // nothing applies before synced
    const s = realm.stream();
    s.send('chamber', { path: '/prod/tenants/', rules: view('/').rules }, 2);
    s.send('chamber', { path: '/prod/tenants/t-1/', rules: view('/prod/tenants/t-1/').rules }, 3);
    s.send('surprise', { from: 'a newer server' });
    await s.handled();
    expect(c.chamberPath(ctx('t-1'))).toBe('/prod/tenants/');
    expect(c.revision()).toBe(1);
    s.send('synced', { chambers: 2 });
    await vi.waitFor(() => expect(c.chamberPath(ctx('t-1'))).toBe('/prod/tenants/t-1/'));
    expect(c.revision()).toBe(2);
    expect(c.revision(ctx('t-1'))).toBe(3);
    expect(changed).toHaveBeenCalledTimes(2);

    // then each change applies as it arrives
    s.send('chamber', { path: '/prod/tenants/t-1/loc-1/', rules: view('/x/', undefined, true).rules }, 4);
    await vi.waitFor(() => expect(c.bool('beta', ctx('t-1', 'loc-1'), false)).toBe(true));
    expect(c.revision(ctx('t-1', 'loc-1'))).toBe(4);
    expect(changed).toHaveBeenCalledTimes(3);
    s.send('deleted', { path: '/prod/tenants/t-1/' });
    await vi.waitFor(() => expect(c.chamberPath(ctx('t-1', 'loc-2'))).toBe('/prod/tenants/'));
    expect(c.chamberPath(ctx('t-1', 'loc-1'))).toBe('/prod/tenants/t-1/loc-1/');
    expect(changed).toHaveBeenCalledTimes(4);

    // an unchanged view takes the new revision without notifying
    s.send('chamber', { path: '/prod/tenants/t-1/loc-1/', rules: view('/x/', undefined, true).rules }, 9);
    await vi.waitFor(() => expect(c.revision(ctx('t-1', 'loc-1'))).toBe(9));
    expect(changed).toHaveBeenCalledTimes(4);
    expect(onError).not.toHaveBeenCalled();
    expect(realm.streams).toHaveLength(1);
  });

  it('fills from the stream after a failed first load', async () => {
    shortestWaits();
    const realm = fakeRealm(() => new Response('{"errors":["unavailable"]}', { status: 503 }));
    const c = client(realm.fetch, { streaming: true });
    await expect(c.start()).rejects.toMatchObject({ status: 503 });
    await vi.waitFor(() => expect(realm.streams).toHaveLength(1), { timeout: 3000 });
    realm.stream().snapshot([view('/prod/tenants/'), view('/prod/tenants/t-1/', 5)]);
    await vi.waitFor(() => expect(c.isReady()).toBe(true));
    expect(c.revision(ctx('t-1'))).toBe(5);
    await expect(c.start()).resolves.toBeUndefined();
  });

  it('drops the paths a reconnected stream did not send, after its synced', async () => {
    shortestWaits();
    const realm = fakeRealm(() => new Response('{"errors":["unavailable"]}', { status: 503 }));
    const c = client(realm.fetch, { streaming: true });
    await c.start().catch(() => {});
    await vi.waitFor(() => expect(realm.streams).toHaveLength(1), { timeout: 3000 });
    realm.stream().snapshot([view('/prod/tenants/'), view('/prod/tenants/t-1/'), view('/prod/tenants/t-2/')]);
    await vi.waitFor(() => expect(c.chamberPath(ctx('t-2'))).toBe('/prod/tenants/t-2/'));

    realm.stream().end();
    await vi.waitFor(() => expect(realm.streams).toHaveLength(2), { timeout: 3000 });
    const changed = vi.fn();
    c.subscribe(changed);
    const s = realm.stream();
    s.chamber(view('/prod/tenants/'));
    s.chamber(view('/prod/tenants/t-1/', 8));
    await s.handled();
    expect(c.chamberPath(ctx('t-2'))).toBe('/prod/tenants/t-2/');
    s.send('synced', { chambers: 2 });
    await vi.waitFor(() => expect(c.chamberPath(ctx('t-2'))).toBe('/prod/tenants/'));
    expect(c.revision(ctx('t-1'))).toBe(8);
    expect(changed).toHaveBeenCalledTimes(1);
  });

  it('drops the paths a resync did not send', async () => {
    shortestWaits();
    const realm = fakeRealm(() => ({ chambers: [view('/prod/tenants/')] }));
    const c = client(realm.fetch, { streaming: true });
    await c.start();
    await vi.waitFor(() => expect(realm.streams).toHaveLength(1));
    const s = realm.stream();
    s.snapshot([view('/prod/tenants/'), view('/prod/tenants/t-1/'), view('/prod/tenants/t-2/')]);
    await vi.waitFor(() => expect(c.chamberPath(ctx('t-2'))).toBe('/prod/tenants/t-2/'));

    s.snapshot([view('/prod/tenants/'), view('/prod/tenants/t-1/', 4)]);
    await vi.waitFor(() => expect(c.chamberPath(ctx('t-2'))).toBe('/prod/tenants/'));
    expect(c.revision(ctx('t-1'))).toBe(4);
    expect(realm.streams).toHaveLength(1);
  });

  it('keeps the view held for an error entry in the stream, and reports it', async () => {
    shortestWaits();
    const realm = fakeRealm(() => ({ chambers: [view('/prod/tenants/'), view('/prod/tenants/t-1/', 2, true)] }));
    const onError = errorSpy();
    const c = client(realm.fetch, { streaming: true, onError });
    await c.start();
    await vi.waitFor(() => expect(realm.streams).toHaveLength(1));
    realm.stream().snapshot([view('/prod/tenants/'), { path: '/prod/tenants/t-1/', error: 'could not parse' }]);
    // let synced apply
    realm.stream().chamber(view('/prod/tenants/t-9/'));
    await vi.waitFor(() => expect(c.chamberPath(ctx('t-9'))).toBe('/prod/tenants/t-9/'));
    expect(c.bool('beta', ctx('t-1'), false)).toBe(true);
    expect(c.revision(ctx('t-1'))).toBe(2);
    // reported, as the Go SDK logs it
    expect(onError).toHaveBeenCalledWith(
      new RealmError(
        'the chamber view of /prod/tenants/t-1/ was not built (the server could not build it: could not parse); keeping the last one received',
      ),
    );
  });

  it('reports events that are not subtree events, keeping the views', async () => {
    shortestWaits();
    const realm = fakeRealm(() => ({ chambers: [view('/prod/tenants/'), view('/prod/tenants/t-1/', 2, true)] }));
    const onError = errorSpy();
    const c = client(realm.fetch, { streaming: true, onError });
    await c.start();
    await vi.waitFor(() => expect(realm.streams).toHaveLength(1));
    const s = realm.stream();
    s.snapshot([view('/prod/tenants/'), view('/prod/tenants/t-1/', 2, true)]);

    s.send('chamber', 'not json');
    await vi.waitFor(() => expect(onError).toHaveBeenCalledTimes(1));
    expect(onError.mock.calls[0]?.[0].message).toBe('the server sent an event that is not JSON');
    s.send('chamber', { path: '/prod/tenants/t-1/', rules: [] });
    await vi.waitFor(() => expect(onError).toHaveBeenCalledTimes(2));
    expect(c.bool('beta', ctx('t-1'), false)).toBe(true);

    // a resync after an event whose path went unread drops nothing it cannot be sure of
    s.snapshot([view('/prod/tenants/')]);
    s.chamber(view('/prod/tenants/t-9/'));
    await vi.waitFor(() => expect(c.chamberPath(ctx('t-9'))).toBe('/prod/tenants/t-9/'));
    expect(c.chamberPath(ctx('t-1'))).toBe('/prod/tenants/t-1/');
    // the next one does
    s.snapshot([view('/prod/tenants/')]);
    await vi.waitFor(() => expect(c.chamberPath(ctx('t-1'))).toBe('/prod/tenants/'));
    expect(realm.streams).toHaveLength(1);
  });

  it('ends the stream at an event without a path, from a server that does not stream subtrees', async () => {
    vi.useFakeTimers();
    cleanup.push(() => vi.useRealTimers());
    shortestWaits();
    const realm = fakeRealm(() => ({ chambers: [view('/prod/tenants/'), view('/prod/tenants/t-1/', 2, true)] }));
    const onError = errorSpy();
    const c = client(realm.fetch, { streaming: true, onError });
    await c.start();
    await vi.waitFor(() => expect(realm.streams).toHaveLength(1));
    const s = realm.stream();
    s.snapshot([view('/prod/tenants/'), view('/prod/tenants/t-1/', 2, true)]);

    // a single-chamber event, from a server that ignores subtree=true
    s.send('chamber', { rules: {} });
    await vi.waitFor(() => expect(onError).toHaveBeenCalledTimes(1));
    expect(onError.mock.calls[0]?.[0]).toBeInstanceOf(NotSubtreeError);
    expect(onError.mock.calls[0]?.[0].message).toMatch(/an event has no "path"/);
    // the views stay, and the stream is retried after minutes, not seconds
    expect(c.bool('beta', ctx('t-1'), false)).toBe(true);
    await vi.advanceTimersByTimeAsync(29_000);
    expect(realm.streams).toHaveLength(1);
    await vi.advanceTimersByTimeAsync(1_000);
    expect(realm.streams).toHaveLength(2);
  });
});

describe('ServerClient resuming streams', () => {
  it('asks each stream to continue from the position it holds, and for every view when one did not', async () => {
    vi.useFakeTimers();
    cleanup.push(() => vi.useRealTimers());
    shortestWaits();
    const root = view('/prod/tenants/');
    const tenant = (beta: boolean) => view('/prod/tenants/t-1/', undefined, beta);
    const realm = fakeRealm(() =>
      Response.json({ data: { chambers: [root, tenant(false)] } }, { headers: { 'X-Realm-Position': 'p&1' } }),
    );
    const onError = errorSpy();
    const c = client(realm.fetch, { streaming: true, onError });
    await c.start();
    const changed = vi.fn();
    c.subscribe(changed);
    await vi.waitFor(() => expect(realm.streams).toHaveLength(1));
    const watch = '/v1/chambers/prod/tenants/?subtree=true&watch=true';
    expect(realm.requests).toEqual(['/v1/chambers/prod/tenants/?subtree=true', `${watch}&since=p%261`]);

    // nothing changed since
    realm.stream().send('synced', { chambers: 2, resumed: true, position: 'p&2' });
    realm.stream().send('position', { position: 'p&3' });
    // reported, and the last position stays
    realm.stream().send('position', {});
    await realm.stream().handled();
    expect(onError).toHaveBeenCalledTimes(1);
    expect(onError.mock.calls[0]?.[0].message).toBe('the server sent a position event without a "position"');
    expect(changed).not.toHaveBeenCalled();
    realm.stream().end();
    await vi.advanceTimersByTimeAsync(500);
    expect(realm.requests.at(-1)).toBe(`${watch}&since=p%263`);

    // what changed applies, but the client then knows of too few chambers
    realm.stream().chamber(tenant(true));
    realm.stream().send('synced', { chambers: 3, resumed: true, position: 'p&4' });
    await vi.waitFor(() => expect(onError).toHaveBeenCalledTimes(2));
    expect(onError.mock.calls[1]?.[0].message).toBe(
      'the stream resumed with 3 chambers, and the client knows of 2; asking for every view again',
    );
    expect(c.bool('beta', ctx('t-1'), false)).toBe(true);
    expect(changed).toHaveBeenCalledTimes(1);

    // it asks for every view after the shortest wait, as this stream delivered
    await vi.advanceTimersByTimeAsync(500);
    expect(realm.requests.at(-1)).toBe(watch);
    realm.stream().chamber(root);
    realm.stream().chamber(tenant(false));
    realm.stream().send('synced', { chambers: 2, position: 'p&5' });
    await vi.waitFor(() => expect(c.bool('beta', ctx('t-1'), true)).toBe(false));
    realm.stream().end();
    await vi.advanceTimersByTimeAsync(500);
    expect(realm.requests.at(-1)).toBe(`${watch}&since=p%265`);

    // what cannot be read may have said that the stream resumed
    realm.stream().send('synced', '{not json');
    await vi.waitFor(() => expect(onError).toHaveBeenCalledTimes(3));
    expect(onError.mock.calls[2]?.[0].message).toBe(
      'the stream resumed with an unknown number of chambers, and the client knows of 2; asking for every view again',
    );
    await vi.advanceTimersByTimeAsync(500);
    expect(realm.requests.at(-1)).toBe(watch);
    expect(c.chamberPath(ctx('t-1'))).toBe('/prod/tenants/t-1/');
    expect(realm.requests).toHaveLength(6);
  });
});

describe('ServerClient with a path', () => {
  it('reads one chamber, and reports its path once it has arrived', async () => {
    const realm = fakeRealm(() => ({ rules: { beta: { type: 'boolean', value: true } } }));
    const c = new ServerClient({ address: 'http://realm.test', path: 'prod/web', streaming: false, fetch: realm.fetch });
    cleanup.push(() => c.stop());
    expect(c.chamberPath()).toBeUndefined();
    await c.start();
    expect(realm.requests).toEqual(['/v1/chambers/prod/web/']);
    expect(c.chamberPath(ctx('t-1'))).toBe('/prod/web/');
    expect(c.bool('beta', ctx('t-1'), false)).toBe(true);
  });
});

describe('ServerClient path and template modes', () => {
  // the same chamber, read by path and picked by a template that falls back to its root
  const rules = {
    beta: {
      type: 'boolean',
      value: false,
      targeting: [{ clauses: [{ attribute: 'env', op: 'in', values: ['prod'] }], value: true }],
    },
    tier: {
      type: 'string',
      value: 'basic',
      targeting: [{ clauses: [{ attribute: 'tenantId', op: 'in', values: ['t-1'] }], value: 'gold' }],
    },
  };

  it('answer alike for the same chamber', async () => {
    const byPath = fakeRealm(
      () =>
        new Response(JSON.stringify({ data: { rules } }), {
          headers: { 'Content-Type': 'application/json', 'X-Realm-Revision': '7' },
        })
    );
    const byTemplate = fakeRealm(() => ({ chambers: [{ path: '/prod/', rules, revision: 7 }] }));
    const common = { address: 'http://realm.test', attributes: { env: 'prod' }, streaming: false };
    const clients = [
      new ServerClient({ ...common, path: '/prod/', fetch: byPath.fetch }),
      new ServerClient({ ...common, pathTemplate: '/prod/{tenantId}/', fetch: byTemplate.fetch }),
    ];
    for (const c of clients) cleanup.push(() => c.stop());

    const answers = (c: ServerClient) =>
      [undefined, ctx('t-1'), ctx('t-2')].map((context) => ({
        ready: c.isReady(),
        path: c.chamberPath(context),
        revision: c.revision(context),
        beta: c.bool('beta', context, false),
        tier: c.string('tier', context, 'none'),
        all: c.allFlags(context),
        initial: c.initialState(context),
      }));

    const [path, template] = clients as [ServerClient, ServerClient];
    // before the first load, both serve fallbacks and know no chamber
    expect(answers(template)).toEqual(answers(path));
    expect(answers(path)[1]).toMatchObject({ ready: false, path: undefined, revision: undefined, tier: 'none' });

    await Promise.all(clients.map((c) => c.start()));
    expect(answers(template)).toEqual(answers(path));
    const loaded = defined(answers(path)[1]);
    expect(loaded).toMatchObject({ ready: true, path: '/prod/', revision: 7, beta: true, tier: 'gold' });
    // initial state evaluates as the server's endpoint does: without the process-wide env
    expect(loaded.initial.flags?.beta?.value).toBe(false);
  });
});

describe('Subtree', () => {
  it('tells its listeners of changes only, and keeps the chambers that did not change', () => {
    const onView = vi.fn<(v: View) => void>();
    const subtree = new Subtree('/r/', onView);
    const changed = vi.fn();
    subtree.subscribe(changed);
    const send = (event: string, data: unknown, revision?: number) => subtree.event(event, JSON.stringify(data), revision);

    // the first load, though it brings no view
    subtree.set({ chambers: [{ path: '/r/', error: 'broken' }] });
    expect(subtree.loaded).toBe(true);
    expect(changed).toHaveBeenCalledTimes(1);
    subtree.set({ chambers: [view('/r/', 1), view('/r/x/', 2)] });
    expect(changed).toHaveBeenCalledTimes(2);
    expect(onView.mock.calls.map(([v]) => v.path)).toEqual(['/r/', '/r/x/']);

    // a stream that resumed may send what the client has, and the deletion of what it has not
    const chamber = subtree.get('/r/x/')?.chamber;
    subtree.open('p1');
    expect(send('chamber', view('/r/x/'), 2)).toBe(false);
    expect(send('deleted', { path: '/r/y/' })).toBe(false);
    expect(send('synced', { chambers: 2, resumed: true, position: 'p2' })).toBe(true);
    expect(send('deleted', { path: '/r/y/' })).toBe(true);
    expect(subtree.get('/r/x/')?.chamber).toBe(chamber);
    // a position brings no data
    expect(send('position', { position: 'p3' })).toBe(false);
    expect(changed).toHaveBeenCalledTimes(2);
    expect(onView).toHaveBeenCalledTimes(2);
  });

  it('lets go of what a snapshot that starts over replaces', () => {
    const onView = vi.fn<(v: View) => void>();
    const subtree = new Subtree('/r/', onView);
    subtree.open();
    for (const beta of [false, true, false, true]) {
      subtree.event('chamber', JSON.stringify(view('/r/', undefined, beta)), undefined);
    }
    subtree.event('synced', '{"chambers":1}', undefined);
    expect(onView.mock.calls).toEqual([[subtree.get('/r/')]]);
  });
});

describe('subtree stream conformance', () => {
  it.each(streamCases.cases.map((c) => [c.name, c] as const))('%s', (_name, c) => {
    // the root: the shortest path held
    const held = (c.held as { path: string }[]).map((h) => h.path);
    const subtree = new Subtree(held.length === 0 ? '/' : held.reduce((a, b) => (b.length < a.length ? b : a)));
    if (held.length > 0) subtree.set({ chambers: c.held }, undefined, c.position);
    const streams = c.streams ?? [{ events: defined(c.events) }];
    for (const [i, stream] of streams.entries()) {
      expect(subtree.since, `the position stream ${i + 1} continues from`).toBe(stream.since);
      subtree.open(stream.since);
      for (const [j, ev] of stream.events.entries()) {
        if (ev.read) {
          subtree.set({ chambers: ev.read }, undefined, ev.position);
          continue;
        }
        const raw = typeof ev.data === 'string' ? ev.data : JSON.stringify(ev.data);
        let ended = false;
        try {
          subtree.event(ev.event, raw, ev.id === undefined ? undefined : Number(ev.id));
        } catch (e) {
          // an event the SDK cannot use is skipped, unless it ends the stream
          ended = endsStream(e);
        }
        // without streams, only the views count
        if (c.streams) expect(ended, `stream ${i + 1} ends at event ${j + 1}`).toBe(!!stream.closes && j === stream.events.length - 1);
      }
    }

    // every path the case mentions is held exactly when it expects a view
    const paths = new Set<string>(Object.keys(c.views));
    const mentioned = streams.flatMap((s) => s.events.flatMap((e) => e.read ?? [e.data]));
    for (const entry of [...c.held, ...mentioned]) {
      const path = (entry as { path?: unknown } | null)?.path;
      if (typeof path === 'string') paths.add(path);
    }
    for (const path of paths) {
      const rules = subtree.get(path)?.chamber.rules as Record<string, { value: unknown }> | undefined;
      expect(rules?.msg?.value, path).toBe(c.views[path]);
    }
    for (const [path, revision] of Object.entries(c.revisions ?? {})) {
      expect(subtree.get(path)?.revision, path).toBe(revision);
    }
  });
});
