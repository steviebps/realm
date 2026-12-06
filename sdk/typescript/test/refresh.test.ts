import { readFileSync } from 'node:fs';
import { STATUS_CODES } from 'node:http';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { ServerClient } from '../src/index.js';

// The cases of sdk/conformance/refresh.json, which the Go SDK runs too
// (pkg/refresh_conformance_test.go): a scripted server, and the requests a
// client must make to it, when, and what it serves meanwhile. They run on
// fake timers, against the client's fetch option, from the epoch the cases
// start at.

interface RefreshEvent {
  event: string;
  chamber?: string;
  data?: string;
  at: number;
}

interface RefreshResponse {
  chamber?: string;
  status?: number;
  headers?: Record<string, string>;
  body?: string;
  hang?: boolean;
  events?: RefreshEvent[];
  close?: number;
  silent?: boolean;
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

/** The chamber whose string flag msg is value. */
const msgChamber = (value: string) => JSON.stringify({ rules: { msg: { type: 'string', value } } });

/** The response r describes; a stream's writes are scheduled on the (fake) clock. */
function answer(r: RefreshResponse, signal: AbortSignal | null | undefined): Response {
  const json = { 'Content-Type': 'application/json' };
  if (r.chamber !== undefined) return new Response(`{"data":${msgChamber(r.chamber)}}`, { headers: json });
  if (r.status !== undefined) {
    return new Response(JSON.stringify({ errors: [STATUS_CODES[r.status]] }), {
      status: r.status,
      headers: { ...json, ...r.headers },
    });
  }
  if (r.body !== undefined) return new Response(r.body, { headers: json });
  const encoder = new TextEncoder();
  const timers: ReturnType<typeof setTimeout>[] = [];
  let beat: ReturnType<typeof setInterval> | undefined;
  let halt = () => {};
  const body = new ReadableStream<Uint8Array>({
    start(controller) {
      const write = (text: string) => controller.enqueue(encoder.encode(text));
      halt = () => {
        timers.forEach(clearTimeout);
        clearInterval(beat);
      };
      for (const ev of r.events ?? []) {
        const data = ev.chamber !== undefined ? msgChamber(ev.chamber) : ev.data;
        timers.push(setTimeout(() => write(`event: ${ev.event}\ndata: ${data}\n\n`), ev.at));
      }
      if (!r.silent) beat = setInterval(() => write(': ping\n\n'), 30_000);
      if (r.close !== undefined) {
        timers.push(
          setTimeout(() => {
            halt();
            controller.close();
          }, r.close),
        );
      }
      signal?.addEventListener(
        'abort',
        () => {
          halt();
          controller.error(signal.reason);
        },
        { once: true },
      );
    },
    cancel: () => halt(),
  });
  return new Response(body, {
    headers: { 'Content-Type': 'text/event-stream' },
  });
}

describe('refresh conformance (sdk/conformance/refresh.json)', () => {
  let client: ServerClient | undefined;
  afterEach(() => {
    client?.stop();
    client = undefined;
    vi.useRealTimers();
  });

  it.each(cases.map((c) => [c.name, c] as const))('%s', async (_, tc) => {
    vi.useFakeTimers({ now: new Date('2000-01-01T00:00:00Z') });
    const problems: string[] = [];
    let next = 0;
    let last = Date.now();
    const serving = () => client!.string('msg', undefined, 'default');

    const fetch = async (input: RequestInfo | URL, init?: RequestInit): Promise<Response> => {
      const url = new URL(String(input));
      const kind = url.searchParams.get('watch') === 'true' ? 'watch' : 'read';
      const now = Date.now();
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
        problems.push(
          `request ${i + 1} (${kind}): ${elapsed} ms after the previous one, want ${x.after[0]} to ${x.after[1]}`,
        );
      }
      if (i > 0 && serving() !== tc.exchanges[i - 1]!.serves) {
        problems.push(`before request ${i + 1}, the client serves ${serving()}, want ${tc.exchanges[i - 1]!.serves}`);
      }
      if (x.respond.hang) {
        return new Promise((_, reject) =>
          init?.signal?.addEventListener('abort', () => reject(init.signal!.reason), { once: true }),
        );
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

    // until the last request (or a day, or nothing is left to wait for), then
    // until the case's end
    const day = Date.now() + 24 * 60 * 60_000;
    while (next < tc.exchanges.length && Date.now() < day) {
      const before = Date.now();
      await vi.advanceTimersToNextTimerAsync();
      if (Date.now() === before && vi.getTimerCount() === 0) break;
    }
    expect(next, `the client made ${next} of the ${tc.exchanges.length} requests in a day`).toBe(tc.exchanges.length);
    await vi.advanceTimersByTimeAsync(tc.end ?? 0);
    const want = tc.exchanges.at(-1)!.serves;
    if (serving() !== want) problems.push(`after the last exchange, the client serves ${serving()}, want ${want}`);
    expect(problems).toEqual([]);
  });
});
