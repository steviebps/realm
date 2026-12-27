/// <reference types="node" />
// The Node types are for the tests only; the app itself runs in the browser.
import { test } from 'vitest';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import ts from 'typescript';
import { defined } from '../test/defined.ts';

// The shapes only the UI reads are declared in response.ts. These tests hold
// each to its schema in sdk/schema/openapi.json, which the server's tests hold
// to what it sends: the properties it has, which are required, and the values
// of each string enum. (The wire types shared with the TypeScript SDK are
// held to realm.schema.json by the SDK's tests.)

type Schema = {
  type?: string;
  properties?: Record<string, Schema>;
  required?: string[];
  enum?: string[];
  items?: Schema;
  $ref?: string;
};

const openapi = JSON.parse(readFileSync(new URL('../../../../sdk/schema/openapi.json', import.meta.url), 'utf8')) as {
  components: { schemas: Record<string, Schema> };
};
const schemas = openapi.components.schemas;

/** The schema at a path of property names and `items` below a component. */
const schemaAt = (component: string, ...path: string[]): Schema => {
  let s: Schema | undefined = schemas[component];
  for (const step of path) {
    assert.ok(s, `no schema for ${component} ${path.join('.')}`);
    s = step === 'items' ? s.items : s.properties?.[step];
  }
  assert.ok(s, `no schema for ${component} ${path.join('.')}`);
  return s;
};

// response.ts's type aliases, by name
const source = ts.createSourceFile(
  'response.ts',
  readFileSync(new URL('./response.ts', import.meta.url), 'utf8'),
  ts.ScriptTarget.Latest,
  true
);
const aliases = new Map<string, ts.TypeNode>();
for (const statement of source.statements) {
  if (ts.isTypeAliasDeclaration(statement)) aliases.set(statement.name.text, statement.type);
}

/** The string literals a type is a union of, following aliases; undefined when it is not one. */
const literals = (type: ts.TypeNode): string[] | undefined => {
  const alias =
    ts.isTypeReferenceNode(type) && ts.isIdentifier(type.typeName) ? aliases.get(type.typeName.text) : undefined;
  if (alias) return literals(alias);
  const members = ts.isUnionTypeNode(type) ? type.types : [type];
  const values = members.map((t) =>
    ts.isLiteralTypeNode(t) && ts.isStringLiteral(t.literal) ? t.literal.text : undefined
  );
  return values.every((v) => v !== undefined) ? values.sort() : undefined;
};

/** The JSON Schema type of a TypeScript keyword type, or of a union of string literals; undefined for others. */
const kindOf = (type: ts.TypeNode): string | undefined => {
  if (literals(type)) return 'string';
  switch (type.kind) {
    case ts.SyntaxKind.StringKeyword:
      return 'string';
    case ts.SyntaxKind.NumberKeyword:
      return 'number';
    case ts.SyntaxKind.BooleanKeyword:
      return 'boolean';
    default:
      return undefined;
  }
};

/** The properties of the object type alias name: whether each is optional, and its type. */
const propertiesOf = (name: string) => {
  const type = aliases.get(name);
  assert.ok(type && ts.isTypeLiteralNode(type), `response.ts declares no object type ${name}`);
  const props = new Map<string, { optional: boolean; type: ts.TypeNode }>();
  for (const member of type.members) {
    if (ts.isPropertySignature(member) && ts.isIdentifier(member.name) && member.type) {
      props.set(member.name.text, { optional: !!member.questionToken, type: member.type });
    }
  }
  return props;
};

// Each object type the UI declares, and where its schema is.
const objects: [string, string, ...string[]][] = [
  ['Layer', 'Layer'],
  ['Lineage', 'Layers'],
  ['Revision', 'Revision'],
  ['Me', 'Me'],
  ['Provider', 'Me', 'providers', 'items'],
  ['Principal', 'Principal'],
  ['PathRole', 'Principal', 'paths', 'items'],
  ['ApiKey', 'Key'],
  ['NewKey', 'NewKey'],
  ['CreatedKey', 'CreatedKey'],
  ['AccessLogPage', 'AccessLogPage'],
  ['LogPosition', 'AccessLogPage', 'newest'],
  ['AccessLogProblem', 'AccessLogProblem'],
  ['AccessLogEntry', 'AccessLogEntry'],
  ['AccessState', 'AccessLogEntry', 'state'],
  ['AccessSettings', 'AccessSettings'],
  ['GrantSettings', 'AccessSettings', 'access'],
  ['ProviderSettings', 'AccessSettings', 'providers', 'items'],
  ['AccessGrant', 'AccessGrant'],
  ['StoredGrant', 'StoredGrant'],
  ['ListedGrant', 'ListedGrant'],
  ['NewGrant', 'NewGrant'],
];

for (const [name, component, ...path] of objects) {
  void test(`${name} has the properties of ${[component, ...path].join('.')}`, () => {
    const props = propertiesOf(name);
    const schema = schemaAt(component, ...path);
    assert.deepEqual([...props.keys()].sort(), Object.keys(schema.properties ?? {}).sort());
    const required = [...props].filter(([, p]) => !p.optional).map(([n]) => n);
    assert.deepEqual(required.sort(), [...(schema.required ?? [])].sort(), 'required properties');
    for (const [prop, { type }] of props) {
      const wire = schemaAt(component, ...path, prop);
      // the values of an enum; else the UI may name values only of a string the schema enumerates
      if (wire.enum) assert.deepEqual(literals(type), [...wire.enum].sort(), `${name}.${prop}`);
      else assert.equal(literals(type), undefined, `${name}.${prop} names values its schema does not enumerate`);
      // a primitive's type: an integer is a number in TypeScript
      const kind = kindOf(type);
      if (kind && wire.type) assert.equal(kind, wire.type === 'integer' ? 'number' : wire.type, `${name}.${prop}`);
    }
  });
}

test('the string enums the UI names match', () => {
  const named: [string, string, ...string[]][] = [
    ['LayerStatus', 'Layer', 'status'],
    ['Role', 'Principal', 'role'],
    ['KeyAccess', 'Key', 'access'],
    ['AccessLogEntryKind', 'AccessLogEntry', 'kind'],
    ['CheckpointReason', 'AccessLogEntry', 'reason'],
  ];
  for (const [name, component, ...path] of named) {
    assert.deepEqual(
      literals(defined(aliases.get(name))),
      [...defined(schemaAt(component, ...path).enum)].sort(),
      name
    );
  }
});

test('every object type is held to a schema', () => {
  const held = new Set(objects.map(([name]) => name));
  // a chamber as the UI holds it, which the SDK's Chamber describes on the wire
  const notWire = new Set(['Chamber']);
  for (const [name, type] of aliases) {
    if (ts.isTypeLiteralNode(type) && !notWire.has(name)) assert.ok(held.has(name), `${name} is not held to a schema`);
  }
});
