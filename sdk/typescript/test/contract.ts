// Checks HTTP exchanges with a realm server against its OpenAPI document,
// sdk/schema/openapi.json: each response's status, its headers the document
// describes, and its body, or each event of a stream, against the schema of
// the operation that served it. Used by test/openapi.test.ts.
import { readFileSync } from 'node:fs';
import { fileURLToPath, pathToFileURL } from 'node:url';
import { validate } from '@hyperjump/json-schema/openapi-3-2';

const specFile = fileURLToPath(new URL('../../schema/openapi.json', import.meta.url));
const specUri = pathToFileURL(specFile).href;

type Json = Record<string, unknown>;

export const spec = JSON.parse(readFileSync(specFile, 'utf8')) as {
  openapi: string;
  paths: Record<string, Record<string, unknown>>;
  components: { schemas: Record<string, Json>; responses?: Record<string, Json> };
};

/** The methods a path item can hold as fixed fields. */
const fixedMethods = ['get', 'put', 'post', 'delete', 'options', 'head', 'patch', 'trace', 'query'];

/** An operation of the document: its method and path template. */
export interface Operation {
  method: string;
  template: string;
  op: Json;
}

/** Every operation the document describes, additionalOperations included. */
export function operations(): Operation[] {
  const out: Operation[] = [];
  for (const [template, item] of Object.entries(spec.paths)) {
    for (const method of fixedMethods) {
      if (item[method]) out.push({ method: method.toUpperCase(), template, op: item[method] as Json });
    }
    for (const [method, op] of Object.entries((item.additionalOperations ?? {}) as Record<string, Json>)) {
      out.push({ method, template, op });
    }
  }
  return out;
}

/**
 * The template that serves a request path, as the server's router chooses:
 * the longest literal prefix wins. A parameter matches any rest of the path,
 * slashes included, since chamber paths span segments.
 */
export function templateFor(path: string): string | undefined {
  let best: string | undefined;
  let bestLiteral = -1;
  for (const template of Object.keys(spec.paths)) {
    const [literal, ...rest] = template.split(/\{[^}]+\}/);
    const matches = rest.length === 0 ? path === literal : path.startsWith(literal!);
    if (matches && literal!.length > bestLiteral) {
      best = template;
      bestLiteral = literal!.length;
    }
  }
  return best;
}

/** A JSON pointer fragment, escaped for a URI. */
function pointer(...parts: string[]): string {
  return '#' + parts.map((p) => '/' + encodeURIComponent(p.replaceAll('~', '~0').replaceAll('/', '~1'))).join('');
}

/** Resolves a local $ref of the document, such as a shared response. */
function deref(node: Json): Json {
  const ref = node.$ref;
  if (typeof ref !== 'string' || !ref.startsWith('#/')) return node;
  let cur: unknown = spec;
  for (const part of ref.slice(2).split('/')) {
    cur = (cur as Json)[part.replaceAll('~1', '/').replaceAll('~0', '~')];
  }
  return deref(cur as Json);
}

/**
 * The canonical pointer parts of the node at path: each local $ref met on the
 * way (a shared response or header, say) is followed.
 */
function locate(path: string[]): string[] {
  let at: string[] = [];
  let cur: unknown = spec;
  for (const part of path) {
    const ref = (cur as Json).$ref;
    if (typeof ref === 'string' && ref.startsWith('#/')) {
      at = ref.slice(2).split('/').map((p) => p.replaceAll('~1', '/').replaceAll('~0', '~'));
      cur = resolve(at);
    }
    at = [...at, part];
    cur = (cur as Json)[part];
  }
  return at;
}

/** Validates value against the schema at the given pointer into the document. */
export async function check(value: unknown, ...path: string[]): Promise<string[]> {
  const output = await validate(specUri + pointer(...locate(path)), value as never, 'DETAILED');
  if (output.valid) return [];
  const errors: string[] = [];
  const walk = (o: { instanceLocation?: string; absoluteKeywordLocation?: string; errors?: unknown[] }) => {
    if (!o.errors?.length) errors.push(`${o.instanceLocation} fails ${o.absoluteKeywordLocation?.replace(specUri, '')}`);
    for (const e of o.errors ?? []) walk(e as never);
  };
  walk(output as never);
  return errors;
}

/** One server-sent event, as OpenAPI 3.2 models an event-stream item. */
export interface ServerEvent {
  event?: string;
  data?: string;
  id?: string;
  retry?: number;
}

/** Parses the text of an event stream into its events, comments dropped. */
export function parseEvents(text: string): ServerEvent[] {
  const events: ServerEvent[] = [];
  let cur: ServerEvent = {};
  let data: string[] = [];
  for (const line of text.split(/\r\n|\r|\n/)) {
    if (line === '') {
      if (data.length) cur.data = data.join('\n');
      if (Object.keys(cur).length) events.push(cur);
      cur = {};
      data = [];
      continue;
    }
    if (line.startsWith(':')) continue;
    const colon = line.indexOf(':');
    const field = colon < 0 ? line : line.slice(0, colon);
    let value = colon < 0 ? '' : line.slice(colon + 1);
    if (value.startsWith(' ')) value = value.slice(1);
    if (field === 'data') data.push(value);
    else if (field === 'event' || field === 'id') cur[field] = value;
    else if (field === 'retry' && /^\d+$/.test(value)) cur.retry = Number(value);
  }
  return events;
}

/** The documented response of op for status: its own, its range's, or the default. */
function responseFor(op: Json, status: number): [string, Json] | undefined {
  const responses = (op.responses ?? {}) as Record<string, Json>;
  for (const key of [String(status), `${String(status)[0]}XX`, 'default']) {
    if (responses[key]) return [key, deref(responses[key])];
  }
  return undefined;
}

/** What the checks saw: each operation and documented response exercised. */
export const seen = new Set<string>();

export interface Exchange {
  method: string;
  url: string;
  status: number;
  headers: Headers;
  /** The body: parsed JSON, the text of a stream, or other text. */
  body: string;
}

/**
 * Checks one exchange against the document and returns the problems found.
 * A stream's body is the text read from it, which may end mid-event: the
 * last, unterminated event is not checked.
 */
export async function checkExchange(x: Exchange): Promise<string[]> {
  const path = new URL(x.url).pathname;
  const template = templateFor(path);
  const where = `${x.method} ${path} ${x.status}`;
  if (!template) return [`${where}: no path of the document serves ${path}`];
  const found = operations().find((o) => o.template === template && o.method === x.method);
  if (!found) return [`${where}: ${template} has no ${x.method} operation`];
  const res = responseFor(found.op, x.status);
  if (!res) return [`${where}: ${x.method} ${template} documents no ${x.status} response`];
  const [key, response] = res;
  seen.add(`${x.method} ${template} ${key}`);

  const problems: string[] = [];
  for (const [name, header] of Object.entries((response.headers ?? {}) as Record<string, Json>)) {
    const value = x.headers.get(name);
    if (value === null) {
      if (header.required) problems.push(`${where}: missing header ${name}`);
      continue;
    }
    const schema = (header.schema ?? {}) as Json;
    const typed = schema.type === 'integer' ? Number(value) : value;
    for (const e of await check(typed, ...responsePath(found, key), 'headers', name, 'schema')) {
      problems.push(`${where}: header ${name}: ${e}`);
    }
  }

  const content = (response.content ?? {}) as Record<string, Json>;
  const mediaType = (x.headers.get('content-type') ?? '').split(';')[0]!.trim();
  if (!Object.keys(content).length) {
    if (x.body !== '' && x.status !== 204) problems.push(`${where}: a body where the document describes none`);
    return problems;
  }
  const media = content[mediaType];
  if (!media) {
    return [...problems, `${where}: content type ${mediaType}, documented: ${Object.keys(content).join(', ')}`];
  }
  const at = [...responsePath(found, key), 'content', mediaType];
  if (media.itemSchema) {
    // drop a trailing event the read cut short
    const text = x.body.slice(0, Math.max(x.body.lastIndexOf('\n\n'), 0) + 2);
    for (const event of parseEvents(text)) {
      problems.push(...(await checkEvent(event, at)).map((e) => `${where}: ${e}`));
    }
    return problems;
  }
  if (media.schema) {
    let body: unknown = x.body;
    if (mediaType.endsWith('json')) {
      try {
        body = JSON.parse(x.body);
      } catch {
        return [...problems, `${where}: the body is not JSON: ${x.body.slice(0, 200)}`];
      }
    }
    problems.push(...(await check(body, ...at, 'schema')).map((e) => `${where}: ${e}`));
  }
  return problems;
}

/** The pointer parts of a response of op. */
function responsePath(o: Operation, key: string): string[] {
  const item = spec.paths[o.template]!;
  const base = item[o.method.toLowerCase()] ? [o.method.toLowerCase()] : ['additionalOperations', o.method];
  return ['paths', o.template, ...base, 'responses', key];
}

/**
 * Checks an event against the item schema at `at` (a media type), then its
 * data against the contentSchema of the event's own schema, which JSON
 * Schema only annotates: each item schema is a oneOf of events told apart by
 * the const of their event field.
 */
async function checkEvent(event: ServerEvent, at: string[]): Promise<string[]> {
  const problems = (await check(event, ...at, 'itemSchema')).map((e) => `event ${event.event}: ${e}`);
  if (problems.length) return problems;
  seen.add(`event ${event.event ?? 'message'}`);
  const item = deref(resolve(locate([...at, 'itemSchema'])));
  for (const branch of (item.oneOf ?? [item]) as Json[]) {
    const props = (deref(branch).properties ?? {}) as Record<string, Json>;
    if ((props.event?.const ?? 'message') !== (event.event ?? 'message')) continue;
    if (!props.data?.contentSchema) return [];
    let data: unknown;
    try {
      data = JSON.parse(event.data ?? '');
    } catch {
      return [`event ${event.event}: data is not JSON: ${event.data}`];
    }
    const base = [...at, 'itemSchema', ...(item.oneOf ? ['oneOf', String((item.oneOf as Json[]).indexOf(branch))] : [])];
    return (await check(data, ...base, 'properties', 'data', 'contentSchema')).map((e) => `event ${event.event} data: ${e}`);
  }
  return [`event ${event.event}: no event of the item schema matches`];
}

/** The node at the given pointer parts of the document. */
function resolve(...parts: (string | string[])[]): Json {
  let cur: unknown = spec;
  for (const p of parts.flat()) cur = (cur as Json)[p];
  return cur as Json;
}
