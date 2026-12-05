import { readFileSync } from 'node:fs';
import { Ajv2020 } from 'ajv/dist/2020.js';
import formats from 'ajv-formats';
import ts from 'typescript';
import { describe, expect, it } from 'vitest';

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

// The declarations of src/types.ts: each interface's properties, whether
// optional, and each union of string literals.
function declarations() {
  const file = ts.createSourceFile(
    'types.ts',
    readFileSync(new URL('../src/types.ts', import.meta.url), 'utf8'),
    ts.ScriptTarget.Latest,
  );
  const literals = (type: ts.TypeNode | undefined): string[] | undefined => {
    if (!type || !ts.isUnionTypeNode(type)) return undefined;
    const values = type.types.map((t) =>
      ts.isLiteralTypeNode(t) && ts.isStringLiteral(t.literal) ? t.literal.text : undefined,
    );
    return values.every((v) => v !== undefined) ? (values as string[]).sort() : undefined;
  };
  const interfaces = new Map<string, Map<string, { optional: boolean; literals?: string[] }>>();
  const unions = new Map<string, string[]>();
  const others: string[] = [];
  for (const statement of file.statements) {
    if (ts.isInterfaceDeclaration(statement)) {
      const props = new Map<string, { optional: boolean; literals?: string[] }>();
      for (const member of statement.members) {
        if (ts.isPropertySignature(member) && ts.isIdentifier(member.name)) {
          props.set(member.name.text, {
            optional: member.questionToken !== undefined,
            literals: literals(member.type),
          });
        }
      }
      interfaces.set(statement.name.text, props);
    } else if (ts.isTypeAliasDeclaration(statement)) {
      const values = literals(statement.type);
      if (values) unions.set(statement.name.text, values);
      else others.push(statement.name.text);
    }
  }
  return { interfaces, unions, others };
}

describe('the wire schema and src/types.ts', () => {
  const { interfaces, unions, others } = declarations();
  // the $defs each type of src/types.ts declares
  const objects: Record<string, string> = {
    Chamber: 'Chamber',
    Flag: 'Flag',
    TargetingRule: 'TargetingRule',
    Clause: 'Clause',
    Rollout: 'Rollout',
    Schedule: 'Schedule',
    Schema: 'Constraints',
    EvaluationContext: 'EvaluationContext',
    EvaluatedFlag: 'EvaluatedFlag',
  };
  const enums: Record<string, string> = { FlagType: 'FlagType', Operator: 'Operator', Lifecycle: 'Lifecycle' };
  const maps: Record<string, string> = { EvaluatedFlags: 'EvaluatedFlags' };
  // JSON only the TypeScript SDK reads and writes
  const sdkOnly = new Set(['InitialState']);
  // $defs that declare no type of their own: the format of a string
  const formatsOnly = new Set(['SemanticVersion', 'Time']);

  it('declares every wire type', () => {
    const declared = [...interfaces.keys(), ...unions.keys(), ...others].filter((name) => !sdkOnly.has(name));
    expect(declared.sort()).toEqual([...Object.keys(objects), ...Object.keys(enums), ...Object.keys(maps)].sort());
    const defs = Object.keys(schema.$defs).filter((name) => !formatsOnly.has(name));
    expect(defs.sort()).toEqual([...Object.values(objects), ...Object.values(enums), ...Object.values(maps)].sort());
  });

  it.each(Object.entries(objects))('%s has the properties of $defs/%s', (name, def) => {
    const props = interfaces.get(name)!;
    const node = schema.$defs[def]!;
    expect([...props.keys()].sort()).toEqual(Object.keys(node.properties ?? {}).sort());
    // what the server always writes, the schema requires, and the type does not make optional
    const required = [...props].filter(([, p]) => !p.optional).map(([n]) => n);
    expect(required.sort()).toEqual([...(node.required ?? [])].sort());
  });

  it.each(Object.entries(enums))('%s lists the values of $defs/%s', (name, def) => {
    expect(unions.get(name)).toEqual([...schema.$defs[def]!.enum!].sort());
  });

  it('Schema.type lists the types of $defs/Constraints', () => {
    expect(interfaces.get('Schema')!.get('type')!.literals).toEqual(
      [...schema.$defs.Constraints!.properties!.type!.enum!].sort(),
    );
  });
});
