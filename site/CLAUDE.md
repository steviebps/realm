# site

What a change in the website needs beyond the root `CLAUDE.md`. Paths here are
relative to `site/` unless they start at the repository's root.
`make site-test` lints, typechecks, builds, and tests it, and `npm run dev`
serves it as you edit. `docs/RELEASING.md` says how it is published.

## What is here

- An Astro site, all static files: the landing page (`src/pages/index.astro`)
  and the documentation, which Starlight lays out.
- **The documentation is the repository's own Markdown.** `src/guides.ts`
  lists each page, the file it comes from, and its place in the sidebar, and
  converts what GitHub and the site write differently: links, pictures, and,
  only for the HTML, warning boxes. Change the text in the guide, never here.
  A new guide joins the list, or a test fails.
- Each documentation page is also served as Markdown, at its address with
  `.md` in place of the last slash, because coding agents ask for that.
- `src/landing/` holds the landing page's parts. In each demo, one file decides
  (`rollout.ts`, `inheritance.ts`) and another shows it (`rolloutDemo.ts`,
  `inheritanceDemo.ts`).
- The rollout demo runs `evaluateChamber` from the TypeScript SDK's sources,
  and says so on the page: never replace it with a copy.

## Rules

- **Claim only what the repository shows.** A number or a promise on the
  landing page has a source in `docs/` or the code; when that changes, the
  page does too. Leave out what goes stale by itself, such as the current
  version.
- **The page works without JavaScript**, except for playing with the demos:
  what they show at first is in the HTML, from the same functions.
- Starlight is below 1.0, so its minor versions can break the site. Read its
  changelog before taking one.

## Testing

- `npm test` builds the site first: `test/site.test.ts` reads `dist/`, and
  fails on a link, a section, or a picture that is not there, including a
  repository file that a page links to on GitHub.
- The tests do not open a browser. After a change to the landing page, look at
  it on a phone's width and a desktop's, in both themes, and use its demos with
  the keyboard.
