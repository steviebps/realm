import { trace as otelTrace } from '@opentelemetry/api';
import { readFileSync } from 'node:fs';
import { afterEach, describe, expect, it } from 'vitest';
import { ServerClient, type ServerClientOptions, type Span, type Trace } from '../src/index.js';
import type { Chamber, EvaluationContext } from '../src/types.js';
import { fakeRealm } from './fake-realm.js';

// The cases the Go SDK runs too (pkg/spans_test.go).
const conformance = JSON.parse(readFileSync(new URL('../../conformance/spans.json', import.meta.url), 'utf8')) as {
  chamber: Chamber;
  contexts: { context: EvaluationContext; attributes: Record<string, unknown> }[];
};

// A span that keeps the attributes set on it, as an OpenTelemetry span
// exports them: the last value set for each name.
class TestSpan implements Span {
  readonly attributes: Record<string, unknown> = {};
  sets = 0;
  constructor(readonly recording = true) {}
  isRecording(): boolean {
    return this.recording;
  }
  setAttributes(attributes: Record<string, string | number | boolean>): this {
    this.sets++;
    Object.assign(this.attributes, attributes);
    return this;
  }
}

// A trace API whose active span is whatever a test sets.
class TestTrace implements Trace {
  active: Span | undefined;
  getActiveSpan(): Span | undefined {
    return this.active;
  }
}

let cleanup: (() => unknown)[] = [];
afterEach(async () => {
  for (const fn of cleanup.reverse()) await fn();
  cleanup = [];
});

// setup returns a started client of chamber at /prod/web/, setting
// attributes on the active span of the trace it returns.
async function setup(chamber: unknown) {
  const realm = await fakeRealm();
  cleanup.push(realm.close);
  realm.publish(chamber);
  const trace = new TestTrace();
  const client = new ServerClient({ address: realm.address, path: 'prod/web', trace, streaming: false });
  cleanup.push(() => client.stop());
  await client.start();
  return { client, trace };
}

// inSpan runs reads in a new recording span, and returns the span.
function inSpan(trace: TestTrace, reads: () => void): TestSpan {
  const span = new TestSpan();
  trace.active = span;
  reads();
  trace.active = undefined;
  return span;
}

const checkout = {
  rules: {
    checkout: {
      type: 'boolean',
      value: false,
      targeting: [{ id: 'beta', clauses: [{ attribute: 'tenantId', op: 'in', values: ['acme'] }], value: true }],
    },
    msg: { type: 'string', value: 'hi' },
    cfg: { type: 'custom', value: { a: 1 } },
  },
};

const tenant = (tenantId: string) => ({ attributes: { tenantId } });

describe('ServerClient trace', () => {
  it.each(conformance.contexts.map((c, i) => [i, c] as const))('conformance: context %i', async (_i, c) => {
    const { client, trace } = await setup(conformance.chamber);
    const span = inSpan(trace, () => {
      // a read that returns its fallback sets nothing, so the span shows it
      for (const [key, flag] of Object.entries(conformance.chamber.rules)) {
        if (flag?.type === 'boolean') client.bool(key, c.context, false);
        else if (flag?.type === 'number') client.number(key, c.context, 0);
        else if (flag?.type === 'string') client.string(key, c.context, '');
        else client.json(key, c.context, undefined);
      }
    });
    expect(span.attributes).toEqual(c.attributes);
  });

  it('sets only the values a getter serves, the last one for a flag read again', async () => {
    const { client, trace } = await setup(checkout);
    const span = inSpan(trace, () => {
      // none of these serves the flag's value
      client.bool('missing', undefined, false);
      client.bool('msg', undefined, false);
      client.json('checkout', undefined, {});
      for (const t of ['acme', 'initech']) client.bool('checkout', tenant(t), true);
    });
    expect(span.attributes).toEqual({ 'realm.flag.checkout': false, 'realm.rule.checkout': 'default' });
  });

  it('sets the values pinned reads serve', async () => {
    const { client, trace } = await setup(checkout);
    const span = inSpan(trace, () => {
      const pinned = client.pin(tenant('acme'));
      pinned.bool('checkout', false);
      pinned.string('msg', '');
      pinned.json('cfg', {});
    });
    expect(span.attributes).toEqual({
      'realm.flag.checkout': true,
      'realm.rule.checkout': 'beta',
      'realm.rule.msg': 'default',
      'realm.rule.cfg': 'default',
    });
  });

  it('sets nothing for allFlags and initialState, nor on a span that does not record', async () => {
    const { client, trace } = await setup(checkout);
    const span = inSpan(trace, () => {
      client.allFlags(tenant('acme'));
      client.initialState(tenant('acme'));
    });
    expect(span.sets).toBe(0);

    const idle = new TestSpan(false);
    trace.active = idle;
    expect(client.bool('checkout', tenant('acme'), false)).toBe(true);
    expect(idle.sets).toBe(0);

    trace.active = undefined;
    expect(client.bool('checkout', tenant('acme'), false)).toBe(true);
  });

  it('takes the trace API of @opentelemetry/api', () => {
    const options: ServerClientOptions = { address: 'http://127.0.0.1:1', path: 'prod/web', trace: otelTrace };
    expect(options.trace).toBe(otelTrace);
  });
});
