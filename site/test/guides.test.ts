import { globSync } from 'node:fs';
import { expect, test } from 'vitest';
import { asides, guides, toPage, type Guide } from '../src/guides';

const flags: Guide = { id: 'docs/flags', file: 'docs/guide/flags.md' };
const readme: Guide = { id: 'docs', file: 'README.md', title: 'Quick start', sections: ['Start', 'Install'] };

const body = (guide: Guide, markdown: string) => toPage(guide, markdown).body;

test('every guide of the repository is a page', () => {
  const files = globSync('docs/guide/*.md', { cwd: '..' });
  expect(files.length).toBeGreaterThan(0);
  expect(guides.map(({ file }) => file)).toEqual(expect.arrayContaining(files));
});

test('the heading of a file is the title of its page', () => {
  expect(toPage(flags, '# Write flags\n\nHow to.\n')).toEqual({
    title: 'Write flags',
    body: 'How to.\n',
  });
});

test('a file with Windows line endings makes the same page', () => {
  const markdown = '# T\n\nA\n\n```sh\nrun\n```\n';
  expect(toPage(flags, markdown.replaceAll('\n', '\r\n'))).toEqual(toPage(flags, markdown));
});

test('a file without a heading is refused', () => {
  expect(() => toPage(flags, 'How to.\n')).toThrow('docs/guide/flags.md does not start with');
});

test.each([
  ['another guide', '[a](server.md)', '[a](/docs/server/)'],
  ['a section of another guide', '[a](server.md#server-settings)', '[a](/docs/server/#server-settings)'],
  ['a guide in another directory', '[a](../../sdk/typescript/README.md)', '[a](/docs/typescript-sdk/)'],
  ['a file the site does not show', '[a](../design/auth.md#groups)', '[a](https://github.com/steviebps/realm/blob/master/docs/design/auth.md#groups)'],
  ['a file the site shows only a part of', '[a](../../README.md)', '[a](https://github.com/steviebps/realm/blob/master/README.md)'],
  ['its own section', '[a](#rules)', '[a](#rules)'],
  ['another site', '[a](https://example.com/b.md)', '[a](https://example.com/b.md)'],
  ['a label over two lines', '[a\nb](server.md)', '[a\nb](/docs/server/)'],
])('a link to %s', (_, link, want) => {
  expect(body(flags, `# T\n\n${link}\n`)).toBe(`${want}\n`);
});

test("pictures are the site's copies", () => {
  expect(body(flags, '# T\n\n![a](../assets/a.webp)\n')).toBe('![a](/docs/assets/a.webp)\n');
  expect(body(flags, '# T\n\n<source srcset="../assets/a.webp"><img src="../assets/b.webp">\n')).toBe(
    '<source srcset="/docs/assets/a.webp"><img src="/docs/assets/b.webp">\n',
  );
  expect(() => body(flags, '# T\n\n![a](a.webp)\n')).toThrow('serves only the pictures in docs/assets/');
});

test("GitHub's alerts become Starlight's asides", () => {
  expect(asides('> [!WARNING]\n> Read this.\n>\n> Twice.\n\nAfter.\n')).toBe(
    ':::caution\nRead this.\n\nTwice.\n:::\n\nAfter.\n',
  );
  expect(() => asides('> [!DANGER]\n> No.\n')).toThrow('unknown kind, DANGER');
});

test('code is left as it is', () => {
  const code = '1. Run:\n\n   ```md\n   [a](server.md)\n   > [!WARNING]\n   ```\n';
  expect(asides(body(flags, `# T\n\n${code}`))).toBe(code);
});

test('a page can be made of some sections of a file', () => {
  const text = '# realm\n\n## Why\n\nNo.\n\n## Start\n\nRun it.\n\n```sh\n## not a heading\n```\n\n## How\n\nNo.\n\n## Install\n\nGet it.\n';
  expect(toPage(readme, text)).toMatchObject({
    title: 'Quick start',
    body: 'Run it.\n\n```sh\n## not a heading\n```\n\n## Install\n\nGet it.\n',
  });
  expect(() => toPage(readme, '# realm\n\n## Start\n\nRun it.\n')).toThrow('README.md has no "## Install" section');
});
