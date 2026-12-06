import { readFileSync } from 'node:fs';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { ServerClient } from '../src/index.js';

// The cases of sdk/conformance/refresh.json, which the Go SDK runs too
// (pkg/refresh_conformance_test.go): a scripted server, and the requests a
// client must make to it, when, and what it serves meanwhile. They run on
// fake timers, against the client's fetch option.

interface RefreshEvent {
  event: string;
  chamber?: string;
  data?: unknown;
  at: number;
}

interface RefreshResponse {
  chamber?: string;
  status?: number;
  headers?: Record<string, string>;
  body?: unknown;
  events?: RefreshEvent[];
  close?: number;
  heartbeat?: boolean;
}

interface RefreshExchange {
  request: 'read' | 'watch';
  after: [number, number];
  respond: RefreshResponse;
  serves: string;
}

interface RefreshCase {
  name: string;
  streaming: boolean;
  pollingInterval: number;
  end?: number;
  exchanges: RefreshExchange[];
}

const cases = (
  JSON.parse(readFileSync(new URL('../../conformance/refresh.json', import.meta.url), 'utf8')) as {
    cases: RefreshCase[];
  }
).cases;

const statusText: Record<number, string> = {
  401: 'Unauthorized',
  403: 'Forbidden',
  404: 'Not Found',
  429: 'Too Many Requests',
  500: 'Internal Server Error',
  502: 'Bad Gateway',
  503: 'Service Unavailable',
};

/** The chamber whose string flag msg is value. */
const msgChamber = (value: string) => ({ rules: { msg: { type: 'string', value } } });

/** Data as the cases write it: a string as written, else its JSON. */
const raw = (data: unknown) => (typeof data === 'string' ? data : JSON.stringify(data));

/** The response r describes; a stream's writes are scheduled on the (fake) clock. */
function answer(r: RefreshResponse, signal: AbortSignal | null | undefined): Response {
  const json = { 'Content-Type': 'application/json' };
  if (r.chamber !== undefined) return new Response(JSON.stringify({ data: msgChamber(r.chamber) }), { headers: json });
  if (r.status !== undefined) {
    return new Response(JSON.stringify({ errors: [statusText[r.status] ?? 'error'] }), {
      status: r.status,
      statusText: statusText[r.status],
      headers: { ...json, ...r.headers },
    });
  }
  if (r.body !== undefined) {
    if (typeof r.body === 'string') return new Response(r.body, { headers: { 'Content-Type': 'text/html' } });
    return new Response(JSON.stringify(r.body), { headers: json });
  }
  const encoder = new TextEncoder();
  const timers: ReturnType<typeof setTimeout>[] = [];
  let open = true;
  const body = new ReadableStream<Uint8Array>({
    start(controller) {
      const write = (text: string) => open && controller.enqueue(encoder.encode(text));
      const stop = (error?: unknown) => {
        if (!open) return;
        open = false;
        timers.forEach(clearTimeout);
        if (error === undefined) controller.close();
        else controller.error(error);
      };
      for (const ev of r.events ?? []) {
        const data = ev.chamber !== undefined ? JSON.stringify(msgChamber(ev.chamber)) : raw(ev.data);
        timers.push(setTimeout(() => write(`event: ${ev.event}\ndata: ${data}\n\n`), ev.at));
      }
      if (r.heartbeat ?? true) {
        const beat = () => {
          write(': ping\n\n');
          timers.push(setTimeout(beat, 30_000));
        };
        timers.push(setTimeout(beat, 30_000));
      }
      if (r.close !== undefined) timers.push(setTimeout(() => stop(), r.close));
      signal?.addEventListener('abort', () => stop(signal.reason), { once: true });
    },
    cancel() {
      open = false;
      timers.forEach(clearTimeout);
    },
  });
  return new Response(body, { headers: { 'Content-Type': 'text/event-stream' } });
}

describe('refresh conformance (sdk/conformance/refresh.json)', () => {
  afterEach(() => {
    vi.useRealTimers();
  });

  it.each(cases.map((c) => [c.name, c] as const))('%s', async (_, tc) => {
    vi.useFakeTimers();
    const problems: string[] = [];
    let next = 0;
    let last = Date.now();
    let finished = false;
    let client: ServerClient | undefined;
    const serving = () => client!.string('msg', undefined, 'default');

    const fetch = async (input: RequestInfo | URL, init?: RequestInit): Promise<Response> => {
      const url = new URL(String(input));
      const kind = url.searchParams.get('watch') === 'true' ? 'watch' : 'read';
      const now = Date.now();
      if (finished) throw new DOMException('stopped', 'AbortError');
      if (next === tc.exchanges.length) {
        problems.push(`an unexpected ${kind}, ${now - last} ms after the last request`);
        return answer({ status: 418 }, init?.signal);
      }
      const i = next++;
      const x = tc.exchanges[i]!;
      const elapsed = now - last;
      last = now;
      if (url.pathname !== '/v1/chambers/app/') problems.push(`request ${i + 1}: path ${url.pathname}`);
      if (kind !== x.request) problems.push(`request ${i + 1}: a ${kind}, want a ${x.request}`);
      if (elapsed < x.after[0] || elapsed > x.after[1]) {
        problems.push(`request ${i + 1} (${kind}): ${elapsed} ms after the previous one, want ${x.after[0]} to ${x.after[1]}`);
      }
      if (i > 0 && serving() !== tc.exchanges[i - 1]!.serves) {
        problems.push(`before request ${i + 1}, the client serves ${serving()}, want ${tc.exchanges[i - 1]!.serves}`);
      }
      return answer(x.respond, init?.signal);
    };

    client = new ServerClient({
      address: 'http://realm.test',
      path: '/app/',
      streaming: tc.streaming,
      pollingInterval: tc.pollingInterval,
      onError: () => {},
      fetch,
    });
    await client.start().catch(() => {});

    // until the last request, then until the case's end
    const day = Date.now() + 24 * 60 * 60_000;
    while (next < tc.exchanges.length && Date.now() < day) await vi.advanceTimersToNextTimerAsync();
    expect(next, `the client made ${next} of the ${tc.exchanges.length} requests in a day`).toBe(tc.exchanges.length);
    const lastExchange = tc.exchanges.at(-1)!;
    const end = Math.max(tc.end ?? 0, ...(lastExchange.respond.events ?? []).map((e) => e.at), lastExchange.respond.close ?? 0);
    await vi.advanceTimersByTimeAsync(end);
    if (serving() !== lastExchange.serves) {
      problems.push(`after the last exchange, the client serves ${serving()}, want ${lastExchange.serves}`);
    }
    finished = true;
    client.stop();
    expect(problems).toEqual([]);
  });
});
