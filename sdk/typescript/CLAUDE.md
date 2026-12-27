# sdk/typescript

What a change in the TypeScript SDK needs beyond the root `CLAUDE.md` and
`sdk/CLAUDE.md`. Paths here are relative to `sdk/typescript/` unless they
start at the repository's root. `make sdk-test` lints, typechecks, tests,
and builds it.

## What is here

- TypeScript SDK: `ServerClient` (local evaluation, a port of
  `pkg/targeting.go`; what it follows is a `Source` in `src/source.ts`:
  `ChamberSource` for `path`, `SubtreeSource` for `pathTemplate` via
  `src/template.ts` and `src/subtree.ts`, as the Go SDK's `pkg/snapshot.go`;
  `src/validate.ts` refuses the chambers Go's `json.Unmarshal` refuses)
- `BrowserClient` (server evaluation; `src/storage.ts` caches evaluated values
  per context for offline start)
- the `meter` option's `realm.flag.evaluations` in `src/metrics.ts` and the
  `trace` option's span attributes in `src/spans.ts` (structural OTel types,
  no dependency)
- visitor IDs (`src/visitor.ts`: a random key in a first-party cookie for
  visitors who aren't signed in, read by `serverVisitorId` from a request and
  `browserVisitorId` from `document.cookie`)
- `@steviebps/realm-sdk/react` (`src/react.ts`: provider + hooks over a
  `BrowserClient`; server rendering and hydration read the client's
  construction-time `initialState` / `bootstrap`, made by
  `ServerClient.initialState`)

## Testing

- The TypeScript SDK's tests wait with `vi.waitFor` or a promise, or advance a
  fake clock (`vi.useFakeTimers`); its lint refuses a promise that waits on
  `setTimeout`. It refuses non-null assertions too: sources use a type or a
  guard, and tests `defined(value)` (`test/defined.ts`).
