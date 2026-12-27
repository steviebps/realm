// Checks HTTP exchanges with a realm server against its OpenAPI document,
// sdk/schema/openapi.json: each response's status, the headers the document
// describes, and its body, or each event of a stream, against the schema of
// the operation that served it. Used by test/openapi.e2e.test.ts, and
// test/openapi.test.ts checks the document itself with it.
import { readFileSync } from 'node:fs';
import { registerSchema, validate, type Validator } from '@hyperjump/json-schema/openapi-3-2';
import type { ServerSentEvent } from '../src/sse.js';
import { defined } from './defined.js';

type Json = Record<string, unknown>;

function read(file: string): Json {
  return JSON.parse(readFileSync(new URL(`../../schema/${file}`, import.meta.url), 'utf8')) as Json;
}

// Both files are registered once, side by side as the server serves them, so
// the document's relative references into the wire schema resolve.
const base = 'https://realm.invalid/v1/';
export const spec = read('openapi.json') as {
  openapi: string;
  paths: Record<string, Json>;
  webhooks: Record<string, Json>;
  components: { schemas: Record<string, Json> };
};
registerSchema(read('realm.schema.json') as never, `${base}realm.schema.json`);
registerSchema(spec as never, `${base}openapi.json`, 'https://spec.openapis.org/oas/3.2/dialect');

/** The methods a path item can hold as fixed fields. */
const fixedMethods = ['get', 'put', 'post', 'delete', 'options', 'head', 'patch', 'trace', 'query'];

/** An operation of the document: its method, path template, and where it is. */
export interface Operation {
  method: string;
  template: string;
  op: Json;
  /** The pointer parts of the operation in the document. */
  at: string[];
}

/** Every operation the document describes, additionalOperations included. */
export const operations: Operation[] = Object.entries(spec.paths).flatMap(([template, item]) => [
  ...fixedMethods
    .filter((m) => item[m])
    .map((m) => ({ method: m.toUpperCase(), template, op: item[m] as Json, at: ['paths', template, m] })),
  ...Object.entries((item.additionalOperations ?? {}) as Record<string, Json>).map(([method, op]) => ({
    method,
    template,
    op,
    at: ['paths', template, 'additionalOperations', method],
  })),
]);

/**
 * The template that serves a request path, as the server's router chooses:
 * the longest literal prefix wins. A parameter matches any rest of the path,
 * slashes included, since chamber paths span segments.
 */
export function templateFor(path: string): string | undefined {
  let best: string | undefined;
  let bestLiteral = -1;
  for (const template of Object.keys(spec.paths)) {
    const [literal = '', ...rest] = template.split(/\{[^}]+\}/);
    const matches = rest.length === 0 ? path === literal : path.startsWith(literal);
    if (matches && literal.length > bestLiteral) {
      best = template;
      bestLiteral = literal.length;
    }
  }
  return best;
}

const unescape = (part: string) => part.replaceAll('~1', '/').replaceAll('~0', '~');
const escape = (part: string) => part.replaceAll('~', '~0').replaceAll('/', '~1');

/**
 * The node at path in the document, and its canonical pointer parts: each
 * local $ref met on the way (a shared response or header, an event's schema)
 * is followed, the last one included.
 */
export function at(path: string[]): { parts: string[]; node: Json } {
  let parts: string[] = [];
  let node = spec as unknown as Json;
  const follow = () => {
    while (typeof node.$ref === 'string' && node.$ref.startsWith('#/')) {
      parts = node.$ref.slice(2).split('/').map(unescape);
      node = parts.reduce<Json>((n, p) => n[p] as Json, spec as unknown as Json);
    }
  };
  for (const part of path) {
    follow();
    parts = [...parts, part];
    node = node[part] as Json;
  }
  follow();
  return { parts, node };
}

const validators = new Map<string, Promise<Validator>>();

/** Validates value against the schema at path in the document, returning the problems. */
export async function check(value: unknown, ...path: string[]): Promise<string[]> {
  const uri = `${base}openapi.json#` + at(path).parts.map((p) => '/' + encodeURIComponent(escape(p))).join('');
  if (!validators.has(uri)) validators.set(uri, validate(uri));
  const output = (await defined(validators.get(uri)))(value as never, 'DETAILED') as Output;
  if (output.valid) return [];
  const errors: string[] = [];
  const walk = (o: Output) => {
    if (!o.errors?.length) errors.push(`${o.instanceLocation} fails ${o.absoluteKeywordLocation?.replace(`${base}openapi.json`, '')}`);
    o.errors?.forEach(walk);
  };
  walk(output);
  return errors;
}

/** The parts of a validation's DETAILED output these checks read. */
interface Output {
  valid: boolean;
  instanceLocation?: string;
  absoluteKeywordLocation?: string;
  errors?: Output[];
}

/** The operationIds of the operations whose responses were checked. */
export const seen = new Set<string>();

export interface Exchange {
  method: string;
  url: string;
  status: number;
  headers: Headers;
  /** The body as text; empty for a stream. */
  body: string;
  /** The events of a stream, as the SDKs read them. */
  events?: ServerSentEvent[];
}

/** Checks one exchange against the document and returns the problems found. */
export async function checkExchange(x: Exchange): Promise<string[]> {
  const path = new URL(x.url).pathname;
  const template = templateFor(path);
  const where = `${x.method} ${path} ${x.status}`;
  if (!template) return [`${where}: no path of the document serves ${path}`];
  const found = operations.find((o) => o.template === template && o.method === x.method);
  if (!found) return [`${where}: ${template} has no ${x.method} operation`];
  const responses = (found.op.responses ?? {}) as Json;
  const key = [String(x.status), `${String(x.status)[0]}XX`, 'default'].find((k) => responses[k]);
  if (!key) return [`${where}: ${x.method} ${template} documents no ${x.status} response`];
  seen.add(found.op.operationId as string);
  const response = [...found.at, 'responses', key];

  const problems: string[] = [];
  for (const name of Object.keys(at(response).node.headers ?? {})) {
    const value = x.headers.get(name);
    if (value === null) {
      if (at([...response, 'headers', name]).node.required) problems.push(`${where}: missing header ${name}`);
      continue;
    }
    for (const e of await check(value, ...response, 'headers', name, 'schema')) problems.push(`${where}: header ${name}: ${e}`);
  }

  const content = (at(response).node.content ?? {}) as Record<string, Json>;
  const mediaType = defined((x.headers.get('content-type') ?? '').split(';')[0]).trim();
  if (!Object.keys(content).length) {
    if (x.body !== '') problems.push(`${where}: a body where the document describes none`);
    return problems;
  }
  const media = content[mediaType];
  if (!media) return [...problems, `${where}: content type ${mediaType}, documented: ${Object.keys(content).join(', ')}`];
  const mediaAt = [...response, 'content', mediaType];
  if (media.itemSchema) {
    for (const event of x.events ?? []) problems.push(...(await checkEvent(event, mediaAt)).map((e) => `${where}: ${e}`));
    return problems;
  }
  let body: unknown = x.body;
  if (mediaType.endsWith('json')) {
    try {
      body = JSON.parse(x.body);
    } catch {
      return [...problems, `${where}: the body is not JSON: ${x.body.slice(0, 200)}`];
    }
  }
  return [...problems, ...(await check(body, ...mediaAt, 'schema')).map((e) => `${where}: ${e}`)];
}

/**
 * Checks an event against the item schema at mediaAt, then its data against
 * the contentSchema of the event's own schema, which JSON Schema only
 * annotates: an item schema is one event's schema, or a oneOf of events
 * told apart by the const of their event field.
 */
async function checkEvent(event: ServerSentEvent, mediaAt: string[]): Promise<string[]> {
  const item = { event: event.event, data: event.data, ...(event.id === undefined ? {} : { id: event.id }) };
  const problems = (await check(item, ...mediaAt, 'itemSchema')).map((e) => `event ${event.event}: ${e}`);
  if (problems.length) return problems;
  const itemAt = [...mediaAt, 'itemSchema'];
  const branches = (at(itemAt).node.oneOf as Json[] | undefined)?.map((_, i) => [...itemAt, 'oneOf', String(i)]) ?? [itemAt];
  const branch = branches.find((b) => (at([...b, 'properties', 'event']).node.const ?? 'message') === event.event);
  if (!branch) return [`event ${event.event}: no event of the item schema matches`];
  let data: unknown;
  try {
    data = JSON.parse(event.data);
  } catch {
    return [`event ${event.event}: data is not JSON: ${event.data}`];
  }
  return (await check(data, ...branch, 'properties', 'data', 'contentSchema')).map((e) => `event ${event.event} data: ${e}`);
}
