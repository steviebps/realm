import { createServer, type IncomingMessage, type ServerResponse } from 'node:http';
import type { AddressInfo } from 'node:net';
import { vi } from 'vitest';
import { BrowserClient, type EvaluationContext, type StorageAdapter } from '../src/index.js';
import { defined } from './defined.js';

/** A fetch that answers with what respond returns, without a network, and rejects when it throws. */
export function fetchFrom(respond: (url: URL, init?: RequestInit) => Response | Promise<Response>): typeof fetch {
  return (input, init) =>
    new Promise((resolve) => resolve(respond(new URL(input instanceof Request ? input.url : input), init)));
}

/** A mock onError. */
export const errorSpy = () => vi.fn<(e: Error) => void>();

/** A request the fake server received, and when (Date.now()). */
export interface FakeRequest {
  method: string;
  url: string;
  auth: string | undefined;
  body: string;
  at: number;
}

// fakeRealm serves one chamber the way the realm server does, and lets tests
// push changes to open event streams.
export async function fakeRealm() {
  let chamber: unknown = { rules: { beta: { type: 'boolean', value: false } } };
  const streams = new Set<{ res: ServerResponse; send: () => void }>();
  const requests: FakeRequest[] = [];
  let status = 200;
  let hang = false;
  // The revision reported with each read and event, like a server on
  // transactional storage; none by default.
  let revision: string | undefined;
  // A test's own answer to some requests, like a proxy in front of the
  // server: it returns true when it has answered.
  let intercept: ((req: FakeRequest, res: ServerResponse) => boolean) | undefined;

  const evaluate = (body: string) => {
    const ctx = body ? (JSON.parse(body) as { key?: string }) : {};
    // a stand-in for server-side evaluation: beta is on for user "vip"
    const c = chamber as { rules: Record<string, { type: string; value: unknown }> };
    return {
      flags: Object.fromEntries(
        Object.entries(c.rules).map(([k, f]) => [k, { type: f.type, value: ctx.key === 'vip' ? true : f.value }]),
      ),
    };
  };

  const serve = async (req: IncomingMessage, res: ServerResponse) => {
    let body = '';
    for await (const chunk of req) body += chunk;
    const request = { method: defined(req.method), url: defined(req.url), auth: req.headers.authorization, body, at: Date.now() };
    requests.push(request);
    if (hang) return; // never respond, like a server behind a dead network
    if (intercept?.(request, res)) return;
    if (status !== 200) {
      res.writeHead(status, { 'Content-Type': 'application/json' });
      res.end(JSON.stringify({ errors: ['not allowed'] }));
      return;
    }
    const isEvaluate = request.url.startsWith('/v1/evaluate/');
    const payload = () => JSON.stringify(isEvaluate ? evaluate(body) : chamber);
    if (request.url.endsWith('?watch=true')) {
      res.writeHead(200, { 'Content-Type': 'text/event-stream' });
      const stream = {
        res,
        send: () =>
          res.write(`event: ${isEvaluate ? 'flags' : 'chamber'}\n${revision ? `id: ${revision}\n` : ''}data: ${payload()}\n\n`),
      };
      streams.add(stream);
      res.on('close', () => streams.delete(stream));
      stream.send();
      return;
    }
    res.writeHead(200, { 'Content-Type': 'application/json', ...(revision ? { 'X-Realm-Revision': revision } : {}) });
    res.end(JSON.stringify({ data: JSON.parse(payload()) as unknown }));
  };
  const server = createServer((req, res) => void serve(req, res));
  await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve));
  const address = `http://127.0.0.1:${(server.address() as AddressInfo).port}`;

  return {
    address,
    requests,
    streams,
    setStatus: (s: number) => (status = s),
    setHang: (h: boolean) => (hang = h),
    intercept: (fn: ((req: FakeRequest, res: ServerResponse) => boolean) | undefined) => (intercept = fn),
    /** Writes text, such as a malformed event, to every open stream. */
    write(text: string) {
      for (const s of streams) s.res.write(text);
    },
    /** Sets the revision reported from now on, or none. */
    setRevision: (r: string | undefined) => (revision = r),
    publish(next: unknown) {
      chamber = next;
      for (const s of streams) s.send();
    },
    dropStreams() {
      for (const s of streams) s.res.destroy();
    },
    close: () => {
      server.closeAllConnections();
      return new Promise<void>((resolve) => server.close(() => resolve()));
    },
  };
}

// seedStorage evaluates for context against the server at address once,
// leaving its values in storage.
export async function seedStorage(address: string, storage: StorageAdapter, context: EvaluationContext, path?: string) {
  const client = new BrowserClient({ address, path, context, storage, streaming: false });
  try {
    await client.start();
  } finally {
    client.stop();
  }
}

// memoryStorage is a synchronous StorageAdapter, like localStorage, whose
// items tests can read and seed.
export function memoryStorage() {
  const items = new Map<string, string>();
  return {
    items,
    getItem: (key: string) => items.get(key) ?? null,
    setItem: (key: string, value: string) => void items.set(key, value),
    removeItem: (key: string) => void items.delete(key),
  };
}
