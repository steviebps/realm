import { readdirSync, readFileSync } from 'node:fs';
import { join, relative } from 'node:path';
import { fileURLToPath } from 'node:url';
import ts from 'typescript';
import { describe, expect, it } from 'vitest';

// Every TypeScript and JavaScript block in the repository's markdown (```ts,
// ```tsx, ```js, ```jsx) typechecks against the SDK's source, imported as
// @steviebps/realm-sdk and @steviebps/realm-sdk/react, under the SDK's own
// compiler options: a doc can't go on importing an export, passing an
// option, or using a type that the SDK no longer has, nor import what it
// doesn't use. Each block is a module of its own; snippets/globals.d.ts
// declares the names blocks use without defining them. A block that isn't
// meant to compile, such as pseudo-code, opts out with nocheck after its
// language: ```ts nocheck.
//
// This checks types, not behavior: it can't see what fails only at run time,
// such as a route pattern a web framework's version refuses.
// docs/snippets_test.go does the same for Go blocks.

const sdk = fileURLToPath(new URL('..', import.meta.url));
const repo = join(sdk, '../..');
const posix = (path: string) => path.replaceAll('\\', '/');

// the languages checked, each also the extension of the module checked
const languages = new Set(['ts', 'tsx', 'js', 'jsx']);

interface Snippet {
  doc: string; // the document, from the repository's root
  line: number; // the line of the block's opening fence, from 1
  indent: number; // the fence's indentation, removed from each line
  file: string; // the module the block is checked as
  code: string;
}

// The markdown below dir, except in dot directories and node_modules.
function markdown(dir: string): string[] {
  return readdirSync(dir, { withFileTypes: true }).flatMap((entry) => {
    const path = join(dir, entry.name);
    if (entry.isDirectory()) return entry.name.startsWith('.') || entry.name === 'node_modules' ? [] : markdown(path);
    return entry.name.endsWith('.md') ? [path] : [];
  });
}

// The blocks of a markdown document that this test checks.
function snippets(doc: string, text: string): Snippet[] {
  const lines = text.split(/\r?\n/);
  const found: Snippet[] = [];
  for (let i = 0; i < lines.length; i++) {
    const open = /^( *)(`{3,}|~{3,})(.*)$/.exec(lines[i]!);
    if (!open) continue;
    const [, spaces = '', fence = '', info = ''] = open;
    const close = new RegExp(`^ *${fence[0]}{${fence.length},} *$`);
    let end = i + 1;
    while (end < lines.length && !close.test(lines[end]!)) end++;
    const [lang = '', ...words] = info.trim().split(/\s+/);
    if (languages.has(lang) && !words.includes('nocheck')) {
      // the fence's indentation, as in a list item
      const code = lines.slice(i + 1, end).map((line) => line.replace(new RegExp(`^ {0,${spaces.length}}`), ''));
      const file = join(sdk, 'test/snippets', `${doc.replaceAll('/', '_')}_${i + 1}.${lang}`);
      found.push({ doc, line: i + 1, indent: spaces.length, file: posix(file), code: code.join('\n') });
    }
    i = end;
  }
  return found;
}

const all = markdown(repo).flatMap((path) => snippets(posix(relative(repo, path)), readFileSync(path, 'utf8')));
const globals = posix(join(sdk, 'test/snippets/globals.d.ts'));

const config = ts.readConfigFile(join(sdk, 'tsconfig.json'), ts.sys.readFile);
const parsed = ts.parseJsonConfigFileContent(config.config, ts.sys, sdk);
const options: ts.CompilerOptions = {
  ...parsed.options,
  noEmit: true,
  allowJs: true,
  checkJs: true,
  moduleDetection: ts.ModuleDetectionKind.Force,
  noUnusedLocals: true, // for unused imports; see check
  paths: {
    '@steviebps/realm-sdk': [posix(join(sdk, 'src/index.ts'))],
    '@steviebps/realm-sdk/react': [posix(join(sdk, 'src/react.ts'))],
  },
};

// A program of every block, each a module in test/snippets, beside globals.d.ts.
const sources = new Map(all.map((s) => [s.file, s.code]));
const host = ts.createCompilerHost(options, true);
const { fileExists, getSourceFile, readFile } = host;
host.fileExists = (name) => sources.has(name) || fileExists(name);
host.readFile = (name) => sources.get(name) ?? readFile(name);
host.getSourceFile = (name, version, ...rest) => {
  const code = sources.get(name);
  return code === undefined ? getSourceFile(name, version, ...rest) : ts.createSourceFile(name, code, version, true);
};
const program = ts.createProgram({ rootNames: [globals, ...sources.keys()], options, host });

const message = (d: ts.Diagnostic) => ts.flattenDiagnosticMessageText(d.messageText, '\n');

// The block's errors, at their lines in its doc. noUnusedLocals also reports
// what a block declares and leaves unused, as an example may
// (`const unsubscribe = …`); of those, only unused imports are errors.
function check(snippet: Snippet): string[] {
  const source = program.getSourceFile(snippet.file)!;
  const imports = source.statements.filter(ts.isImportDeclaration);
  const unused = (d: ts.Diagnostic) =>
    d.reportsUnnecessary && !imports.some((i) => d.start! >= i.pos && d.start! < i.end);
  return [...program.getSyntacticDiagnostics(source), ...program.getSemanticDiagnostics(source)]
    .filter((d) => !unused(d))
    .map((d) => {
      const { line, character } = source.getLineAndCharacterOfPosition(d.start ?? 0);
      return `${snippet.doc}:${snippet.line + 1 + line}:${snippet.indent + character + 1}: ${message(d)}`;
    });
}

describe('documentation snippets', () => {
  it.each([
    ['a block', 'text\n```ts\na;\n```\n', [[2, 'a;']]],
    ['each language', '```tsx\na;\n```\n```js\nb;\n```\n```jsx\nc;\n```\n', [[1, 'a;'], [4, 'b;'], [7, 'c;']]],
    ['nocheck', '```ts nocheck\na;\n```\n', []],
    ['another language', '```go\na()\n```\n', []],
    ['in a list item', '1. Run:\n\n   ```ts\n   a;\n     b;\n   ```\n', [[3, 'a;\n  b;']]],
    ['a longer fence', '````ts\n```\n````\n', [[1, '```']]],
    ['CRLF', '```ts\r\na;\r\n```\r\n', [[1, 'a;']]],
  ])('extracts %s', (_, text, want) => {
    expect(snippets('doc.md', text).map((s) => [s.line, s.code])).toEqual(want);
  });

  it('finds the docs with blocks', () => {
    const docs = new Set(all.map((s) => s.doc));
    for (const doc of ['README.md', 'docs/design/evaluation.md', 'sdk/typescript/README.md']) {
      expect(docs).toContain(doc);
    }
  });

  it('checks them against the SDK source', () => {
    const files = program.getSourceFiles().map((f) => posix(relative(sdk, f.fileName)));
    expect(files).toContain('src/index.ts');
    expect(files).toContain('src/react.ts');
    expect(files.filter((f) => f.startsWith('dist/'))).toEqual([]);
    const setup = [...(config.error ? [config.error] : []), ...parsed.errors];
    expect([...setup, ...program.getOptionsDiagnostics(), ...program.getGlobalDiagnostics()].map(message)).toEqual([]);
    expect(program.getSemanticDiagnostics(program.getSourceFile(globals)!).map(message)).toEqual([]);
  });

  it.each(all.map((s) => [`${s.doc}:${s.line}`, s] as const))('%s', (_, snippet) => {
    expect(check(snippet)).toEqual([]);
  });
});
