# http/realm-ui

What a change in the React UI needs beyond the root `CLAUDE.md`. Paths here
are relative to `http/realm-ui/` unless they start at the repository's
root. `make ui-test` lints and tests it. `http/CLAUDE.md` is about the
server, and a change to the UI alone does not need it.

## Conventions

- **Wire types come from the TypeScript SDK.** The UI's
  `http/realm-ui/src/models/response.ts` re-exports them (type-only, so the
  Docker UI stage copies just that file) and declares only the shapes the UI
  alone reads, each held to its schema in `sdk/schema/openapi.json`
  (properties, which are required, string enums) by
  `src/models/response.test.ts`. The UI sends every API request through
  `request` (`src/api.ts`; `signOut` alone calls `fetch`, since it ignores the
  answer), which unwraps the envelope and turns each failure into the error
  the UI shows (or the fallback a caller expects for a status). The UI holds
  chambers without null flags (`withoutNullFlags`), which writes refuse. A
  stored one still hides its parents' definitions, so saving lists each one it
  removes and what the chamber serves instead (`nullFlagsIn`, `diffChambers`).
- **One wording for each thing.** The words for rules, values, and changes come
  from `src/utils/describe.ts`, and the names of things from the `GLOSSARY.md`
  at the repository's root, so that a row, the editor, and the history say the
  same.

## Design principles

For a change to what a page shows or how it looks.

- **Show what a flag serves, and to whom, without opening it.** The drawing in
  a flag's row (`FlagDrawing`) does this. Something new that changes what a
  flag serves changes its drawing and its words too.
- **Color says something, or is not there.** `src/index.css` says what each
  color of the palette means. Words or a sign always say it as well: a stripe
  has its sentence, and a line of the diff its `+` or `−`.
- **Review before saving.** The diff (`ConfirmChange`) shows everything saving
  a flag does, including what the user did not ask for, such as removing null
  flags.
- **Refuse where the mistake is made.** A value the server would refuse is
  explained under its input. What a user may not do is not offered, or says
  why.

## Testing

- The UI's tests run on Vitest (`make ui-test`), asserting with
  `node:assert/strict`. A `.test.ts` file tests code that needs no DOM, in
  Node; a `.test.tsx` file renders components with Testing Library in jsdom
  (`vitest.config.ts`, which compiles them with the build's React plugins).
  Component tests render the whole app (`renderApp`) or one component with
  the app's providers (`renderWithApp`, both `src/test/render.tsx`) against
  `FakeRealm` (`src/test/server.ts`), an in-memory realm that answers the
  UI's requests as the API does and records them. Query by role and label,
  as a user finds things, and assert on what the user sees and on the
  requests sent. Never hand `node:assert` a DOM node to compare
  (`assert.equal(screen.queryByText(…), null)`): on failure it describes the
  node by walking its whole document, which takes gigabytes. Assert
  `assert.ok(!screen.queryByText(…))`, `a === b`, or the node's text or
  attributes instead. The UI's lint refuses non-null assertions, as the SDK's
  does: its tests use `defined(value)` (`src/test/defined.ts`).
- A test waits for what it asserts with `findBy…` or `waitFor`, and awaits
  each event of the `user` the render helpers return. No UI test uses a
  timer.
- Every page works in light and dark, on a phone, and from the keyboard. jsdom
  lays nothing out, so no test shows the first two: after a change to how a
  page looks, open it with the `verify-realm` skill in both color schemes and
  at a phone's width, and use what changed from the keyboard.
