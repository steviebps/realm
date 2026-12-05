import { describe, expect, it } from 'vitest';
import { validate } from '@hyperjump/json-schema/openapi-3-2';
import { check, checkExchange, operations, parseEvents, spec, templateFor } from './contract.js';

// The OpenAPI document, sdk/schema/openapi.json, describes realm's HTTP API.
// These tests check the document itself; test/e2e.test.ts checks a real
// server's responses and stream events against it (see test/contract.ts),
// and http/contract_test.go holds it to the routes and methods the server
// serves.

/** Every schema the document holds, as pointer parts into it. */
function schemas(): string[][] {
  const out: string[][] = [];
  const walk = (node: unknown, path: string[]) => {
    if (!node || typeof node !== 'object') return;
    for (const [key, value] of Object.entries(node)) {
      if (['schema', 'itemSchema'].includes(key) && value && typeof value === 'object') out.push([...path, key]);
      else walk(value, [...path, key]);
    }
  };
  walk(spec.paths, ['paths']);
  for (const name of Object.keys(spec.components.schemas)) out.push(['components', 'schemas', name]);
  return out;
}

describe('the OpenAPI document', () => {
  it('is an OpenAPI 3.2 document', async () => {
    const output = await validate('https://spec.openapis.org/oas/3.2/schema-base', spec as never);
    expect(output.valid).toBe(true);
  });

  it('resolves every schema it holds, and every reference into the wire schema', async () => {
    // checking a value compiles the schema, which throws on a reference that does not resolve
    for (const at of schemas()) await check(null, ...at);
  });

  it('documents every response of every operation, with an operationId', () => {
    const ids = new Set<string>();
    for (const { method, template, op } of operations()) {
      const id = op.operationId as string;
      expect(id, `${method} ${template}`).toBeTruthy();
      expect(ids.has(id), `operationId ${id} repeated`).toBe(false);
      ids.add(id);
      expect(Object.keys(op.responses as object).length, `${method} ${template}`).toBeGreaterThan(0);
    }
  });

  it('finds the template of a request path as the server routes it', () => {
    expect(templateFor('/v1/chambers/')).toBe('/v1/chambers/{path}');
    expect(templateFor('/v1/chambers/a/b/')).toBe('/v1/chambers/{path}');
    expect(templateFor('/v1/openapi.json')).toBe('/v1/openapi.json');
    expect(templateFor('/nowhere')).toBeUndefined();
  });

  it('parses event streams as OpenAPI models their items', () => {
    expect(parseEvents(': hi\n\nevent: chamber\nid: 3\ndata: {"a":\ndata: 1}\n\nretry: 10\ndata\n\n')).toEqual([
      { event: 'chamber', id: '3', data: '{"a":\n1}' },
      { retry: 10, data: '' },
    ]);
  });

  it('refuses a response the document does not describe', async () => {
    const problems = await checkExchange({
      method: 'GET',
      url: 'http://realm/v1/chambers/a/',
      status: 200,
      headers: new Headers({ 'content-type': 'application/json' }),
      body: '{"data":{"rulez":{}}}',
    });
    expect(problems.length).toBeGreaterThan(0);
  });
});
