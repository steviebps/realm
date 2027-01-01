// The repository's own Markdown files as pages of the site. They stay as
// GitHub shows them; what GitHub and Starlight write differently is converted
// here.

import path from 'node:path';

/** The repository's address. */
export const GITHUB = 'https://github.com/steviebps/realm';

/** The directory, from the repository's root, of the pictures guides show. The site serves it at the same path. */
export const PICTURES = 'docs/assets';

/** A page of the site made from a Markdown file of the repository. */
export interface Guide {
  /** The page's path on the site, without slashes around it. */
  readonly id: string;
  /** The file's path from the repository's root. */
  readonly file: string;
  /** The page's title, where the file's own heading does not suit the site. */
  readonly title?: string;
  /** The `##` sections that make the page, where it is not the whole file. The first loses its heading. */
  readonly sections?: readonly string[];
}

/** The documentation's pages, as the sidebar groups and orders them. */
export const groups: readonly { readonly label: string; readonly guides: readonly Guide[] }[] = [
  {
    label: 'Start',
    guides: [
      { id: 'docs', file: 'README.md', title: 'Quick start', sections: ['Quick start', 'Install'] },
      { id: 'docs/compare', file: 'docs/guide/compare.md' },
    ],
  },
  {
    label: 'Use flags',
    guides: [
      { id: 'docs/flags', file: 'docs/guide/flags.md' },
      { id: 'docs/go-sdk', file: 'docs/guide/go-sdk.md' },
      { id: 'docs/typescript-sdk', file: 'sdk/typescript/README.md', title: 'TypeScript SDK' },
      { id: 'docs/api', file: 'docs/guide/api.md' },
      { id: 'docs/cached-pages', file: 'docs/guide/cached-pages.md' },
    ],
  },
  {
    label: 'Run realm',
    guides: [
      { id: 'docs/server', file: 'docs/guide/server.md' },
      { id: 'docs/production', file: 'docs/guide/production.md' },
      { id: 'docs/authentication', file: 'docs/guide/authentication.md' },
    ],
  },
];

/** Every page of the documentation. */
export const guides: readonly Guide[] = groups.flatMap((group) => group.guides);

/** The page a file's Markdown makes. */
export interface Page {
  readonly title: string;
  /** What follows the title, still as GitHub's Markdown (see asides). */
  readonly body: string;
}

/**
 * Converts guide's file, given as its text, to its page. Links to files that
 * are pages go to those pages, and links to other files go to GitHub. It throws
 * when the file has no title, lacks a section the page is made of, or shows a
 * picture from outside PICTURES.
 */
export function toPage(guide: Guide, file: string): Page {
  const text = file.replaceAll('\r\n', '\n'); // as git checks files out on Windows
  const heading = /^# (.+)\n/.exec(text);
  const title = guide.title ?? heading?.[1];
  if (title === undefined) throw new Error(`${guide.file} does not start with a "# " heading`);
  const markdown = guide.sections ? pick(guide, guide.sections, text) : text.slice(heading?.[0].length ?? 0);
  return {
    title,
    body: outsideCode(markdown, (prose) => links(guide, prose)).trim() + '\n',
  };
}

// A fenced block, which may be indented in a list.
const FENCE = /^( *)```[\s\S]*?^\1```$/gm;

function outsideCode(markdown: string, convert: (prose: string) => string): string {
  let out = '';
  let end = 0;
  for (const block of markdown.matchAll(FENCE)) {
    out += convert(markdown.slice(end, block.index)) + block[0];
    end = block.index + block[0].length;
  }
  return out + convert(markdown.slice(end));
}

function pick(guide: Guide, names: readonly string[], text: string): string {
  // A `## ` in a code block is not a heading.
  const headings = [...text.replace(FENCE, (block) => block.replace(/#/g, ' ')).matchAll(/^## (.+)$/gm)];
  return names
    .map((name, i) => {
      const at = headings.findIndex((h) => h[1] === name);
      const start = headings[at];
      if (!start) throw new Error(`${guide.file} has no "## ${name}" section`);
      const section = text.slice(start.index, headings[at + 1]?.index);
      return i === 0 ? section.slice(start[0].length) : section;
    })
    .join('');
}

// Starlight's name for each of GitHub's alerts.
const ASIDES: Readonly<Record<string, string>> = {
  NOTE: 'note',
  TIP: 'tip',
  IMPORTANT: 'note',
  WARNING: 'caution',
  CAUTION: 'danger',
};

/**
 * Returns markdown with GitHub's alerts written as Starlight's asides. It throws
 * for an alert of a kind GitHub does not have.
 */
export function asides(markdown: string): string {
  return outsideCode(markdown, (prose) =>
    prose.replace(/^> \[!(\w+)\]\n((?:>.*(?:\n|$))*)/gm, (_, kind: string, quoted: string) => {
      const aside = ASIDES[kind];
      if (!aside) throw new Error(`an alert is of an unknown kind, ${kind}`);
      return `:::${aside}\n${quoted.replace(/^> ?/gm, '').trimEnd()}\n:::\n`;
    }),
  );
}

function links(guide: Guide, prose: string): string {
  // What a URL, an anchor, or a path from the site's root does not start with.
  const link = /(!?)(\[[^\]]*\])\((?![a-z]+:|#|\/)([^)#\s]+)(#[^)\s]*)?\)/g;
  const htmlPicture = /( (?:src|srcset)=")(?![a-z]+:|\/)([^"]+)"/g;
  return prose
    .replace(link, (_, image: string, label: string, to: string, anchor = '') => {
      if (image) return `!${label}(${picture(guide, to)})`;
      const file = fileAt(guide, to);
      const page = guides.find((g) => g.file === file && !g.sections);
      return `${label}(${page ? `/${page.id}/` : `${GITHUB}/blob/master/${file}`}${anchor})`;
    })
    .replace(htmlPicture, (_, attribute: string, to: string) => `${attribute}${picture(guide, to)}"`);
}

// The path from the repository's root of the file guide's file calls to.
function fileAt(guide: Guide, to: string): string {
  return path.posix.join(path.posix.dirname(guide.file), to);
}

// Where the site serves the picture guide's file calls to.
function picture(guide: Guide, to: string): string {
  const file = fileAt(guide, to);
  if (path.posix.dirname(file) !== PICTURES) {
    throw new Error(`${guide.file} shows ${file}, and the site serves only the pictures in ${PICTURES}/`);
  }
  return `/${file}`;
}
