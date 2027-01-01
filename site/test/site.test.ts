// Checks of the built site, dist/, which `npm test` builds first.

import { existsSync, globSync, readFileSync } from 'node:fs';
import { expect, test } from 'vitest';
import { guides } from '../src/guides';

const read = (file: string) => readFileSync(`dist/${file}`, 'utf8');
// Each page by its path on the site, such as /docs/flags/.
const pages = new Map(
  globSync('**/*.html', { cwd: 'dist' }).map((file) => [`/${file.replace(/index\.html$/, '')}`, read(file)]),
);

const REPOSITORY = 'https://github.com/steviebps/realm/';

/** Says what is wrong with the link href of the page at path, if anything is. */
function broken(path: string, href: string): string | undefined {
  if (href.startsWith(REPOSITORY)) {
    const file = /^(?:blob|edit)\/master\/([^#]+)/.exec(href.slice(REPOSITORY.length))?.[1];
    return file && !existsSync(`../${file}`) ? 'no such file in the repository' : undefined;
  }
  const url = new URL(href, `https://site.test${path}`);
  if (url.host !== 'site.test') return undefined;
  const page = pages.get(url.pathname);
  if (page === undefined) return existsSync(`dist${url.pathname}`) ? undefined : 'no such page';
  const id = decodeURIComponent(url.hash.slice(1));
  return id && !page.includes(` id="${id}"`) ? 'no such section' : undefined;
}

test('every link leads somewhere', () => {
  const links = [...pages].flatMap(([path, html]) =>
    // The text of a code sample may hold markup of its own.
    [...html.replace(/<pre[\s\S]*?<\/pre>/g, '').matchAll(/ (?:href|src|srcset)="([^" ]+)"/g)].map(([, href = '']) => ({ path, href: href.replaceAll('&amp;', '&') })),
  );
  expect(links.length).toBeGreaterThan(300);
  expect(links.map((l) => ({ ...l, problem: broken(l.path, l.href) })).filter((l) => l.problem)).toEqual([]);
});

test.each(guides.map(({ id }) => id))('%s is served as a page and as Markdown', (id) => {
  const page = pages.get(`/${id}/`);
  expect(page).toContain(`<link rel="alternate" type="text/markdown" href="/${id}.md"/>`);
  const markdown = read(`${id}.md`);
  expect(page).toContain(`>${/^# (.+)\n/.exec(markdown)?.[1]}</h1>`);
  expect(markdown).not.toMatch(/\]\(\.\.\/|^:::/m);
});

test('a warning of a guide is shown as one', () => {
  expect(pages.get('/docs/authentication/')).toContain('starlight-aside--caution');
});

test('the landing page shows the rollout before its script runs', () => {
  const landing = pages.get('/') ?? '';
  const raised = [...landing.matchAll(/<g class="flag[^"]* on"/g)].length;
  expect(landing.match(/<output id="count"[^>]*>(\d+)</)?.[1]).toBe(String(raised));
  expect(raised).toBeGreaterThan(0);
});
