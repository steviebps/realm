import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import ts from 'typescript';
import { expect, it } from 'vitest';
import { defined } from './defined.js';

// Holds sdk/conformance/api.json, which describes itself, to what the
// TypeScript SDK exports. The Go SDK's test (pkg/api_conformance_test.go)
// holds it to that SDK's exports, and checks the form of its entries.

const { capabilities } = JSON.parse(
  readFileSync(new URL('../../conformance/api.json', import.meta.url), 'utf8'),
) as { capabilities: { name: string; typescript?: string[] }[] };

/** The public members of the types api.json covers, inherited ones too, as `Type.member`. */
function sdkExports(): string[] {
  const index = fileURLToPath(new URL('../src/index.ts', import.meta.url));
  const program = ts.createProgram([index], { module: ts.ModuleKind.NodeNext, strict: true });
  const checker = program.getTypeChecker();
  const module = defined(checker.getSymbolAtLocation(defined(program.getSourceFile(index))));
  return ['ServerClient', 'PinnedClient', 'ServerClientOptions'].flatMap((name) => {
    const symbol = defined(checker.getExportsOfModule(module).find((s) => s.name === name));
    const type = checker.getDeclaredTypeOfSymbol(checker.getAliasedSymbol(symbol));
    return checker
      .getPropertiesOfType(type)
      .filter((p) => !p.declarations?.some(isPrivate))
      .map((p) => `${name}.${p.name}`);
  });
}

const isPrivate = (d: ts.Declaration) =>
  (ts.isPropertyDeclaration(d) || ts.isMethodDeclaration(d)) && ts.isPrivateIdentifier(d.name);

it('sdk/conformance/api.json names what the SDK exports, and nothing else', () => {
  const names = new Set(capabilities.flatMap((c) => c.typescript ?? []));
  expect([...names].sort()).toEqual(sdkExports().sort());
});
