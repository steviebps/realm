import { readFileSync } from 'node:fs';
import { Ajv2020 } from 'ajv/dist/2020.js';
import formats from 'ajv-formats';
import ts from 'typescript';
import { describe, expect, it } from 'vitest';
import { isFlagType, isOperator } from '../src/validate.js';
import { defined } from './defined.js';

// The wire schema, sdk/schema/realm.schema.json, describes the JSON realm
// writes and its writes accept. These tests hold it to the TypeScript SDK's
// types (src/types.ts) and run the shared conformance cases through it;
// pkg/wireschema_test.go holds it to the Go types.

const read = (path: string): unknown => JSON.parse(readFileSync(new URL(path, import.meta.url), 'utf8'));

interface Node {
  properties?: Record<string, Node>;
  required?: string[];
  enum?: string[];
  [keyword: string]: unknown;
}
const schema = read('../../schema/realm.schema.json') as Node & { $id: string; $defs: Record<string, Node> };

// strict refuses keywords it does not know; strictTypes would also have
// each condition (if, then, not) repeat the type its schema already has
const ajv = new Ajv2020({ strict: true, strictTypes: false, allErrors: true });
formats.default(ajv);
ajv.addSchema(schema);
const validator = (def?: string) => {
  const v = ajv.getSchema(def === undefined ? schema.$id : `${schema.$id}#/$defs/${def}`);
  if (!v) throw new Error(`no schema for ${def ?? 'the root'}`);
  return (value: unknown) => {
    const ok = v(value) as boolean;
    return { ok, errors: ajv.errorsText(v.errors) };
  };
};
const chamberValid = validator();

const evaluation = read('../../conformance/evaluation.json') as {
  cases: { name: string; chamber: unknown }[];
  refused: { name: string; chamber: unknown }[];
};
const spans = read('../../conformance/spans.json') as { chamber: unknown };
const constraints = read('../../conformance/constraints.json') as {
  schemas: { name: string; flagType: string; schema: unknown; error?: string }[];
  values: { name: string; schema: unknown }[];
};

describe('the wire schema and the conformance cases', () => {
  // Chambers a read accepts and a write refuses: what a newer server may
  // send, and what an older one stored.
  const lenient = new Set([
    'forward compatibility: an unknown operator never matches',
    'forward compatibility: a flag of an unknown type is omitted',
    'forward compatibility: the schedules of a flag of an unknown type are not read',
    'lenient reads: what a newer server may send, and what a read accepts',
    'a null clause value reads as an empty string, as Go reads it (the server never writes one)',
    'targeting turned off: paused rules never apply',
    'the rule that serves each value: its id, its position when it has none, or default',
  ]);
  it.each(evaluation.cases.map((c) => [c.name, c] as const))('%s', (name, c) => {
    const { ok, errors } = chamberValid(c.chamber);
    if (lenient.has(name)) expect(ok, 'a chamber only a lenient read accepts').toBe(false);
    else expect(ok, errors).toBe(true);
  });

  // What a schema cannot say, so only a write's checks refuse.
  const beyondSchema = new Set([
    'a schedule that ends before it starts',
    'a schedule that ends as it starts',
    'targeting rule ids that are not unique',
  ]);
  it('the span attributes chamber', () => {
    const { ok, errors } = chamberValid(spans.chamber);
    expect(ok, errors).toBe(true);
  });

  it.each(evaluation.refused.map((r) => [r.name, r] as const))('refuses %s', (name, r) => {
    expect(chamberValid(r.chamber).ok).toBe(beyondSchema.has(name));
  });

  // Constraints are refused for what a schema cannot say when their bounds
  // or enum disagree, or they require a property they do not allow.
  const disagreement = /is greater than|is never allowed|is not in properties/;
  const placeholder: Record<string, unknown> = { string: '', number: 0, boolean: false, custom: {} };
  it.each(constraints.schemas.map((c) => [c.flagType, c.name, c] as const))(
    'constraints of a %s flag: %s',
    (_t, _n, c) => {
      const flag = { type: c.flagType, value: placeholder[c.flagType], constraints: c.schema };
      const { ok, errors } = validator('Flag')(flag);
      if (c.error === undefined) expect(ok, errors).toBe(true);
      else expect(ok, `the server refuses it: ${c.error}`).toBe(disagreement.test(c.error));
    },
  );

  it.each(constraints.values.map((c) => [c.name, c] as const))('constraints: %s', (_n, c) => {
    const { ok, errors } = validator('Constraints')(c.schema);
    expect(ok, errors).toBe(true);
  });
});

// The string literals of a union type, sorted, or undefined when type is not one.
function literals(type: ts.TypeNode | undefined): string[] | undefined {
  if (!type || !ts.isUnionTypeNode(type)) return undefined;
  const values = type.types.map((t) =>
    ts.isLiteralTypeNode(t) && ts.isStringLiteral(t.literal) ? t.literal.text : '',
  );
  return values.includes('') ? undefined : values.sort();
}

// The declarations of src/types.ts: each interface's properties, and each
// type alias.
function declarations() {
  const file = ts.createSourceFile(
    'types.ts',
    readFileSync(new URL('../src/types.ts', import.meta.url), 'utf8'),
    ts.ScriptTarget.Latest,
  );
  const interfaces = new Map<string, Map<string, ts.PropertySignature>>();
  const aliases = new Map<string, ts.TypeNode>();
  for (const statement of file.statements) {
    if (ts.isInterfaceDeclaration(statement)) {
      const props = new Map<string, ts.PropertySignature>();
      for (const member of statement.members) {
        if (ts.isPropertySignature(member) && ts.isIdentifier(member.name)) props.set(member.name.text, member);
      }
      interfaces.set(statement.name.text, props);
    } else if (ts.isTypeAliasDeclaration(statement)) {
      aliases.set(statement.name.text, statement.type);
    }
  }
  return { interfaces, aliases };
}

describe('the wire schema and src/types.ts', () => {
  const { interfaces, aliases } = declarations();
  const objects = [
    'Chamber',
    'Flag',
    'TargetingRule',
    'Clause',
    'Rollout',
    'Schedule',
    'Schema',
    'EvaluationContext',
    'EvaluatedFlag',
    'WebhookMessage',
  ];
  const enums = ['FlagType', 'Operator', 'Lifecycle'];
  const wire = [...objects, ...enums, 'EvaluatedFlags'];
  // the $defs entry of a type: types.ts names constraints Schema
  const defOf = (name: string) => (name === 'Schema' ? 'Constraints' : name);
  // JSON only the TypeScript SDK reads and writes
  const sdkOnly = ['InitialState'];
  // $defs that declare no type of their own: string formats, and the keywords constraints on each type may have
  const parts = [
    'SemanticVersion',
    'Time',
    'NumberConstraints',
    'StringConstraints',
    'ObjectConstraints',
    'ArrayConstraints',
    'BooleanConstraints',
  ];

  it('declares every wire type', () => {
    expect([...interfaces.keys(), ...aliases.keys()].sort()).toEqual([...wire, ...sdkOnly].sort());
    expect(Object.keys(schema.$defs).sort()).toEqual([...wire.map(defOf), ...parts].sort());
  });

  it.each(objects)('%s has the properties of its $defs entry', (name) => {
    const props = defined(interfaces.get(name));
    const node = defined(schema.$defs[defOf(name)]);
    expect([...props.keys()].sort()).toEqual(Object.keys(node.properties ?? {}).sort());
    // what the server always writes, the schema requires, and the type does not make optional
    const required = [...props].filter(([, p]) => !p.questionToken).map(([n]) => n);
    expect(required.sort()).toEqual([...(node.required ?? [])].sort());
  });

  it.each(enums)('%s lists the values of its $defs entry', (name) => {
    expect(literals(aliases.get(name))).toEqual([...defined(schema.$defs[name]?.enum)].sort());
  });

  it('Schema.type lists the types of $defs/Constraints', () => {
    expect(literals(interfaces.get('Schema')?.get('type')?.type)).toEqual(
      [...defined(schema.$defs.Constraints?.properties?.type?.enum)].sort(),
    );
  });

  // Their sets hold only values of the types, which list the values of the schema.
  it('reads accept every flag type and operator of the schema', () => {
    expect(defined(schema.$defs.FlagType?.enum).filter((t) => !isFlagType(t))).toEqual([]);
    expect(defined(schema.$defs.Operator?.enum).filter((op) => !isOperator(op))).toEqual([]);
  });
});
