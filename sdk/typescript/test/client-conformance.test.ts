import { readFileSync } from 'node:fs';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { ServerClient, type FallbackReason, type PinnedClient } from '../src/index.js';
import { defined } from './defined.js';
import { errorSpy, fetchFrom } from './fake-realm.js';
import { answer, type ScriptedResponse } from './scripted.js';

// The cases of sdk/conformance/client.json, which describes them and which
// the Go SDK runs too (pkg/client_conformance_test.go). They run on fake
// timers, against the client's fetch option.

type Step =
  | { new: string; path?: string; pathTemplate?: string; pollingInterval?: number; timeout?: number; refused?: boolean }
  | { start: string; fails?: boolean; takes?: number; stopAfter?: number }
  | { stop: string }
  | { pin: string }
  | {
      read: string;
      flag?: string;
      pinned?: boolean;
      attributes?: Record<string, string>;
      serves: string;
      reason?: FallbackReason;
    }
  | { ready: string; answer: boolean }
  | { subscribe: string; attributes?: Record<string, string>; throws?: boolean }
  | { unsubscribe: string }
  | { told: string; served: string[] }
  | { validUntil: string; is: string | null }
  | { reports: string; count: number }
  | { advance: number }
  | { requests: number };

interface ClientCase {
  name: string;
  server: Record<string, ScriptedResponse[]>;
  steps: Step[];
}

const { cases } = JSON.parse(readFileSync(new URL('../../conformance/client.json', import.meta.url), 'utf8')) as {
  cases: ClientCase[];
};

/** text with each {pad n} replaced with n letters. */
const pad = (text: string) => text.replace(/\{pad (\d+)\}/g, (_, n) => 'a'.repeat(Number(n)));

describe('client conformance (sdk/conformance/client.json)', () => {
  interface CaseClient {
    client: ServerClient;
    onError: ReturnType<typeof errorSpy>;
    unsubscribe?: () => void;
    // what the listener read each time it was called
    served: string[];
  }
  const clients = new Map<string, CaseClient>();
  const get = (name: string) => defined(clients.get(name));
  afterEach(() => {
    for (const { client } of clients.values()) client.stop();
    clients.clear();
    vi.restoreAllMocks();
    vi.useRealTimers();
  });

  it.each(cases.map((c) => [c.name, c] as const))('%s', async (_, tc) => {
    vi.useFakeTimers({ now: new Date('2000-01-01T00:00:00Z') });
    const pins = new Map<string, PinnedClient>();
    let requests = 0;
    const fetch = fetchFrom((url, init) => {
      requests++;
      const responses = defined(tc.server[decodeURIComponent(url.pathname).replace('/v1/chambers', '')]);
      const response = defined(responses.length > 1 ? responses.shift() : responses[0]);
      const { body, events } = response;
      const padded = {
        ...response,
        body: body && pad(body),
        events: events?.map((ev) => ({ ...ev, data: ev.data && pad(ev.data) })),
      };
      return answer(padded, init?.signal);
    });

    for (const [i, step] of tc.steps.entries()) {
      const at = `step ${i + 1}`;
      if ('new' in step) {
        const { path, pathTemplate, pollingInterval, timeout } = step;
        const onError = errorSpy();
        const make = () =>
          new ServerClient({
            address: 'http://realm.test',
            path,
            pathTemplate,
            streaming: pollingInterval === undefined,
            pollingInterval,
            requestTimeout: timeout,
            onError,
            fetch,
          });
        if (step.refused) expect(make, at).toThrow(TypeError);
        else clients.set(step.new, { client: make(), onError, served: [] });
      } else if ('start' in step) {
        const { fails = false, takes = 0, stopAfter } = step;
        const { client } = get(step.start);
        const began = Date.now();
        const end = (failed: boolean) => () => ({ failed, took: Date.now() - began });
        if (stopAfter !== undefined) setTimeout(() => client.stop(), stopAfter);
        const ended = client.start().then(end(false), end(true));
        await vi.advanceTimersByTimeAsync(takes);
        expect(await ended, `${at}: start`).toEqual({ failed: fails, took: takes });
      } else if ('stop' in step) {
        get(step.stop).client.stop();
      } else if ('pin' in step) {
        pins.set(step.pin, get(step.pin).client.pin());
      } else if ('read' in step) {
        const { flag = 'msg', attributes, serves: value } = step;
        const { client } = get(step.read);
        const pin = step.pinned ? defined(pins.get(step.read)) : client.pin({ attributes });
        expect(pin.string(flag, 'default'), `${at}: ${flag}`).toBe(value);
        const read = pin.read('string', flag, 'default');
        expect(read.value, `${at}: ${flag}`).toBe(value);
        if (step.reason) expect(read.fallback, `${at}: ${flag}`).toBe(step.reason);
        if (step.pinned) continue;
        expect(client.string(flag, { attributes }, 'default'), `${at}: ${flag}`).toBe(value);
        expect(client.read('string', flag, { attributes }, 'default'), `${at}: ${flag}`).toEqual(read);
      } else if ('ready' in step) {
        expect(get(step.ready).client.isReady(), at).toBe(step.answer);
      } else if ('subscribe' in step) {
        const c = get(step.subscribe);
        const { attributes, throws } = step;
        if (throws) vi.spyOn(console, 'error').mockImplementation(() => {}); // where the client reports it
        c.unsubscribe = c.client.subscribe(() => {
          c.served.push(c.client.string('msg', { attributes }, 'default'));
          if (throws) throw new Error('boom');
        });
      } else if ('unsubscribe' in step) {
        defined(get(step.unsubscribe).unsubscribe)();
      } else if ('told' in step) {
        expect(get(step.told).served, at).toEqual(step.served);
      } else if ('validUntil' in step) {
        const want = step.is === null ? undefined : new Date(step.is);
        expect(defined(pins.get(step.validUntil)).validUntil(), at).toEqual(want);
      } else if ('reports' in step) {
        expect(get(step.reports).onError, at).toHaveBeenCalledTimes(step.count);
      } else if ('advance' in step) {
        await vi.advanceTimersByTimeAsync(step.advance);
      } else {
        expect(requests, `${at}: requests`).toBe(step.requests);
      }
    }
  });
});
