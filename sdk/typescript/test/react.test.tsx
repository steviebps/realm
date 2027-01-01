// @vitest-environment jsdom
import { StrictMode, type ReactNode } from 'react';
import { createRoot } from 'react-dom/client';
import { renderToString } from 'react-dom/server';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { BrowserClient, contextKeyOf, localStorageAdapter, type EvaluationContext } from '../src/index.js';
import {
  RealmProvider,
  useAllFlags,
  useBoolFlag,
  useJsonFlag,
  useNumberFlag,
  useRealmClient,
  useRealmStatus,
  useStringFlag,
} from '../src/react.js';
import { settled } from './act.js';
import { defined } from './defined.js';
import { fakeRealm, seedStorage } from './fake-realm.js';

const betaOn = { rules: { beta: { type: 'boolean', value: true } } };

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

// render mounts node in a detached element; React applies updates on its own
// schedule, so tests wait for the text they expect.
function render(node: ReactNode) {
  const container = document.createElement('div');
  const root = createRoot(container);
  root.render(node);
  let mounted = true;
  const unmount = () => {
    if (mounted) root.unmount();
    mounted = false;
  };
  cleanup.push(unmount);
  return { text: () => container.textContent, rerender: (next: ReactNode) => root.render(next), unmount };
}

function Beta() {
  const beta = useBoolFlag('beta', false);
  const { ready, error } = useRealmStatus();
  const state = error ? `error: ${error.message}` : ready ? 'ready' : 'loading';
  return <p>{`${state} beta=${beta}`}</p>;
}

function app(client: BrowserClient, context?: EvaluationContext) {
  return (
    <RealmProvider client={client} context={context}>
      <Beta />
    </RealmProvider>
  );
}

describe('RealmProvider', () => {
  it('starts the client, renders changes, and stops on unmount', async () => {
    const realm = await setup();
    const client = new BrowserClient({ address: realm.address, path: '/prod/web/' });
    const view = render(app(client));

    await vi.waitFor(() => expect(view.text()).toBe('ready beta=false'));
    await vi.waitFor(() => expect(realm.streams.size).toBe(1));

    realm.publish(betaOn);
    await vi.waitFor(() => expect(view.text()).toBe('ready beta=true'));

    view.unmount();
    await vi.waitFor(() => expect(realm.streams.size).toBe(0));
    expect(client.bool('beta', false)).toBe(true); // the last values stay
  });

  it('does not evaluate again for the same context written another way', async () => {
    const realm = await setup();
    // called as the client evaluates, before the request reaches the server
    const fetch = vi.fn(globalThis.fetch);
    const client = new BrowserClient({ address: realm.address, path: '/prod/web/', fetch });
    const view = render(app(client, { key: 'u1', attributes: { plan: 'pro', region: 'eu', tier: '2' } }));
    await vi.waitFor(() => expect(view.text()).toBe('ready beta=false'));
    await vi.waitFor(() => expect(realm.streams.size).toBe(1));
    const requests = fetch.mock.calls.length;

    // attributes reordered
    await settled(() => view.rerender(app(client, { attributes: { tier: '2', region: 'eu', plan: 'pro' }, key: 'u1' })));
    expect(fetch).toHaveBeenCalledTimes(requests);
    // a number written for a string
    await settled(() => view.rerender(app(client, { key: 'u1', attributes: { region: 'eu', plan: 'pro', tier: 2 } as never })));
    expect(fetch).toHaveBeenCalledTimes(requests);
    expect(view.text()).toBe('ready beta=false');

    // a context that is not the same evaluates again
    await settled(() => view.rerender(app(client, { key: 'u2' })));
    expect(fetch).toHaveBeenCalledTimes(requests + 1);
  });

  it('is ready from the first render with a client that has its evaluation', async () => {
    const realm = await setup();
    const client = new BrowserClient({ address: realm.address, path: '/prod/web/' });
    await client.start();
    cleanup.push(() => client.stop());
    const ready: boolean[] = [];
    function Record() {
      ready.push(useRealmStatus().ready);
      return null;
    }
    await settled(() => {
      render(
        <RealmProvider client={client}>
          <Record />
        </RealmProvider>,
      );
    });
    expect(ready[0]).toBe(true);
    expect(ready).not.toContain(false);
  });

  it('keeps running a client the application started, and one another provider uses', async () => {
    const realm = await setup();
    const own = new BrowserClient({ address: realm.address, path: '/prod/web/' });
    await own.start();
    cleanup.push(() => own.stop());
    const first = render(app(own));
    await vi.waitFor(() => expect(first.text()).toBe('ready beta=false'));
    first.unmount();
    expect(own.isStarted()).toBe(true);

    const shared = new BrowserClient({ address: realm.address, path: '/prod/web/' });
    const a = render(app(shared));
    const b = render(app(shared));
    await vi.waitFor(() => expect(b.text()).toBe('ready beta=false'));
    a.unmount();
    expect(shared.isStarted()).toBe(true);
    b.unmount();
    expect(shared.isStarted()).toBe(false);
  });

  it('re-evaluates when the context changes by value', async () => {
    const realm = await setup();
    const client = new BrowserClient({ address: realm.address });
    const view = render(app(client, { key: 'u1' }));
    await vi.waitFor(() => expect(view.text()).toBe('ready beta=false'));
    await vi.waitFor(() => expect(realm.streams.size).toBe(1));
    expect(realm.requests.map((r) => r.body)).toEqual(['{"key":"u1"}', '{"key":"u1"}']);

    view.rerender(app(client, { key: 'u1' })); // a new object with the same value
    view.rerender(app(client, { key: 'vip' }));
    await vi.waitFor(() => expect(view.text()).toBe('ready beta=true'));
    await vi.waitFor(() => expect(realm.streams.size).toBe(1));
    expect(realm.requests.map((r) => r.body)).toEqual(['{"key":"u1"}', '{"key":"u1"}', '{"key":"vip"}', '{"key":"vip"}']);
  });

  it('leaves one stream open in StrictMode and none after unmount', async () => {
    const realm = await setup();
    const client = new BrowserClient({ address: realm.address });
    const view = render(<StrictMode>{app(client)}</StrictMode>);
    await vi.waitFor(() => expect(view.text()).toBe('ready beta=false'));
    await vi.waitFor(() => expect(realm.streams.size).toBe(1));

    view.unmount();
    await vi.waitFor(() => expect(realm.streams.size).toBe(0));
  });

  it('reports a failed start', async () => {
    const realm = await setup();
    realm.setStatus(403);
    const client = new BrowserClient({ address: realm.address });
    const view = render(app(client));
    await vi.waitFor(() => expect(view.text()).toBe('error: not allowed beta=false'));
  });

  it('turns ready when a failed start recovers', async () => {
    const realm = await setup();
    realm.setStatus(500);
    const client = new BrowserClient({ address: realm.address, onError: () => {} });
    const view = render(app(client, { key: 'vip' }));
    await vi.waitFor(() => expect(view.text()).toBe('error: not allowed beta=false'));

    realm.setStatus(200);
    await vi.waitFor(() => expect(view.text()).toBe('ready beta=true'), { timeout: 3000 });
  });

  it('reports a context that a running client cannot evaluate, without an unhandled rejection', async () => {
    const realm = await setup();
    const unhandled = vi.fn();
    process.on('unhandledRejection', unhandled);
    cleanup.push(() => process.off('unhandledRejection', unhandled));
    const client = new BrowserClient({ address: realm.address, context: { key: 'vip' }, onError: () => {} });
    cleanup.push(() => client.stop());
    // started by the application, so a provider's new context does not restart it
    await client.start();
    const view = render(app(client, { key: 'vip' }));
    await vi.waitFor(() => expect(view.text()).toBe('ready beta=true'));

    realm.setStatus(500);
    view.rerender(app(client, { key: 'u1' }));
    await vi.waitFor(() => expect(view.text()).toBe('error: not allowed beta=false'));
    expect(unhandled).not.toHaveBeenCalled();
  });

  it('is never ready with the previous context\'s values', async () => {
    const realm = await setup();
    const client = new BrowserClient({ address: realm.address, onError: () => {} });
    const seen: string[] = [];
    function Record() {
      const beta = useBoolFlag('beta', false);
      const { ready, error } = useRealmStatus();
      const text = `${error ? `error: ${error.message}` : ready ? 'ready' : 'loading'} beta=${beta}`;
      seen.push(text);
      return <p>{text}</p>;
    }
    const tree = (context: EvaluationContext) => (
      <RealmProvider client={client} context={context}>
        <Record />
      </RealmProvider>
    );
    const view = render(tree({ key: 'vip' }));
    await vi.waitFor(() => expect(view.text()).toBe('ready beta=true'));

    realm.setStatus(500);
    seen.length = 0;
    view.rerender(tree({ key: 'u1' }));
    await vi.waitFor(() => expect(view.text()).toBe('error: not allowed beta=false'));
    expect(seen).not.toContain('ready beta=true');

    realm.setStatus(200);
    await vi.waitFor(() => expect(view.text()).toBe('ready beta=false'), { timeout: 3000 });
  });
});

describe('offline start', () => {
  it('renders stored values for the context before the evaluation, and reports their source', async () => {
    const realm = await setup();
    const storage = localStorageAdapter();
    localStorage.clear();
    cleanup.push(() => localStorage.clear());
    await seedStorage(realm.address, storage, { key: 'vip' });

    function Source() {
      const beta = useBoolFlag('beta', false);
      const { ready, source } = useRealmStatus();
      return <p>{`${ready ? 'ready' : 'loading'} ${source} beta=${beta}`}</p>;
    }
    realm.setHang(true);
    const client = new BrowserClient({ address: realm.address, storage, onError: () => {} });
    const view = render(
      <RealmProvider client={client} context={{ key: 'vip' }}>
        <Source />
      </RealmProvider>,
    );
    await vi.waitFor(() => expect(view.text()).toBe('loading cache beta=true'));

    realm.setHang(false);
    client.stop();
    const online = new BrowserClient({ address: realm.address, storage, bootstrap: { beta: { type: 'boolean', value: true } } });
    view.rerender(
      <RealmProvider client={online}>
        <Source />
      </RealmProvider>,
    );
    await vi.waitFor(() => expect(view.text()).toBe('ready network beta=false'));
  });

  it("never renders another context's stored values", async () => {
    const realm = await setup();
    const storage = localStorageAdapter();
    localStorage.clear();
    cleanup.push(() => localStorage.clear());
    await seedStorage(realm.address, storage, { key: 'vip' });

    // the client's own context has stored values; the provider's does not
    realm.setHang(true);
    const client = new BrowserClient({ address: realm.address, context: { key: 'vip' }, storage, onError: () => {} });
    expect(client.bool('beta', false)).toBe(true);
    const seen: string[] = [];
    function Record() {
      const beta = useBoolFlag('beta', false);
      const { source } = useRealmStatus();
      const text = `${source} beta=${beta}`;
      seen.push(text);
      return <p>{text}</p>;
    }
    const view = render(
      <RealmProvider client={client} context={{ key: 'u1' }}>
        <Record />
      </RealmProvider>,
    );
    await vi.waitFor(() => expect(client.contextKey()).toBe(contextKeyOf({ key: 'u1' })));
    await vi.waitFor(() => expect(view.text()).toBe('undefined beta=false'));
    expect(seen.length).toBeGreaterThan(0);
    expect(seen.every((t) => t === 'undefined beta=false')).toBe(true);
    realm.setHang(false);
  });

  it('renders the values stored for a new context from its first render', async () => {
    const realm = await setup();
    const storage = localStorageAdapter();
    localStorage.clear();
    cleanup.push(() => localStorage.clear());
    await seedStorage(realm.address, storage, { key: 'vip' });

    const client = new BrowserClient({ address: realm.address, storage, onError: () => {} });
    const seen: string[] = [];
    const flags: object[] = [];
    function Record() {
      const beta = useBoolFlag('beta', false);
      flags.push(useAllFlags());
      const { ready, source } = useRealmStatus();
      const text = `${ready ? 'ready' : 'loading'} ${source} beta=${beta}`;
      seen.push(text);
      return <p>{text}</p>;
    }
    // a provider above a sign-in gate: one component renders throughout,
    // another mounts once the user has signed in
    const tree = (context: EvaluationContext, signedIn: boolean) => (
      <StrictMode>
        <RealmProvider client={client} context={context}>
          <Record />
          {signedIn && <Record />}
        </RealmProvider>
      </StrictMode>
    );
    const view = render(tree({ key: 'u1' }, false));
    await vi.waitFor(() => expect(view.text()).toBe('ready network beta=false'));

    realm.setHang(true);
    seen.length = 0;
    flags.length = 0;
    await settled(() => view.rerender(tree({ key: 'vip' }, true)));
    expect(client.contextKey()).toBe(contextKeyOf({ key: 'vip' }));
    expect(view.text()).toBe('loading cache beta=true'.repeat(2));
    // never the fallback, nor the previous context's values
    expect(seen.length).toBeGreaterThan(0);
    expect(seen.filter((t) => t !== 'loading cache beta=true')).toEqual([]);
    // the same object before and after the client switches
    expect(new Set(flags).size).toBe(1);
    realm.setHang(false);
  });
});

describe('hooks', () => {
  it('read each type of flag and every flag', async () => {
    const realm = await setup();
    realm.publish({
      rules: {
        beta: { type: 'boolean', value: true },
        banner: { type: 'string', value: 'hello' },
        limit: { type: 'number', value: 5 },
        quota: { type: 'custom', value: { max: 3 } },
      },
    });
    const client = new BrowserClient({ address: realm.address, streaming: false });
    let renders = 0;
    function Flags() {
      renders++;
      const values = [
        useBoolFlag('beta', false),
        useStringFlag('banner', ''),
        useNumberFlag('limit', 0),
        useJsonFlag('quota', { max: 0 }).max, // an inline fallback must not render in a loop
        useStringFlag('beta', 'wrong type'),
        Object.keys(useAllFlags()).length,
        useRealmClient() === client,
      ];
      return <p>{values.join(' ')}</p>;
    }
    const view = render(
      <RealmProvider client={client}>
        <Flags />
      </RealmProvider>,
    );
    await vi.waitFor(() => expect(view.text()).toBe('true hello 5 3 wrong type 4 true'));
    expect(renders).toBeLessThan(5);
  });

  it('give each component its own copy of a JSON value', async () => {
    const realm = await setup();
    realm.publish({ rules: { quota: { type: 'custom', value: { max: 3 } } } });
    const client = new BrowserClient({ address: realm.address, streaming: false });
    const seen: { max: number }[] = [];
    function Quota() {
      const quota = useJsonFlag('quota', { max: 0 });
      seen.push(quota);
      return <p>{quota.max}</p>;
    }
    const view = render(
      <RealmProvider client={client}>
        <Quota />
      </RealmProvider>,
    );
    await vi.waitFor(() => expect(view.text()).toBe('3'));
    const quota = defined(seen.at(-1));
    quota.max = 99;
    expect(client.json('quota', { max: 0 })).toEqual({ max: 3 });
    expect(client.allFlags().quota?.value).toEqual({ max: 3 });

    // the same copy on every render until the value changes
    view.rerender(
      <RealmProvider client={client}>
        <Quota />
      </RealmProvider>,
    );
    await vi.waitFor(() => expect(view.text()).toBe('99'));
    expect(seen.at(-1)).toBe(quota);
  });

  it('keep a JSON value the same object while only other flags change', async () => {
    const realm = await setup();
    const quota = { type: 'custom', value: { max: 3 } };
    realm.publish({ rules: { quota, limit: { type: 'number', value: 1 } } });
    const client = new BrowserClient({ address: realm.address, streaming: false, pollingInterval: 10 });
    const seen: unknown[] = [];
    function Quota() {
      const value = useJsonFlag('quota', { max: 0 });
      seen.push(value);
      return <i>{value.max}</i>;
    }
    const Limit = () => <b>{useNumberFlag('limit', 0)}</b>;
    const view = render(
      <RealmProvider client={client}>
        <Quota />
        <Limit />
      </RealmProvider>,
    );
    await vi.waitFor(() => expect(view.text()).toBe('31'));
    const renders = seen.length;

    realm.publish({ rules: { quota, limit: { type: 'number', value: 2 } } });
    await vi.waitFor(() => expect(view.text()).toBe('32'));
    expect(seen.length).toBe(renders);

    realm.publish({ rules: { quota: { type: 'custom', value: { max: 4 } }, limit: { type: 'number', value: 2 } } });
    await vi.waitFor(() => expect(view.text()).toBe('42'));
  });

  it('keep their values when the server answers without data', async () => {
    const realm = await setup();
    realm.publish(betaOn);
    const client = new BrowserClient({ address: realm.address, streaming: false, pollingInterval: 10, onError: () => {} });
    const view = render(app(client));
    await vi.waitFor(() => expect(view.text()).toBe('ready beta=true'));

    // a maintenance page in front of the server
    realm.intercept((_req, res) => {
      res.writeHead(200, { 'Content-Type': 'application/json' });
      res.end('{"data":null}');
      return true;
    });
    const seen = realm.requests.length;
    await vi.waitFor(() => expect(realm.requests.length).toBeGreaterThan(seen + 3));
    expect(view.text()).toBe('ready beta=true');
  });

  it('render fallbacks on the server', () => {
    const client = new BrowserClient({ address: 'http://127.0.0.1:1' });
    expect(renderToString(app(client))).toBe('<p>loading beta=false</p>');
  });

  it('throw outside a RealmProvider', () => {
    vi.spyOn(console, 'error').mockImplementation(() => {});
    cleanup.push(() => vi.restoreAllMocks());
    expect(() => renderToString(<Beta />)).toThrow('useBoolFlag must be used within a RealmProvider');
  });
});
