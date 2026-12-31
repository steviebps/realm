# sdk

The contract between the server and its SDKs. Before changing, skipping, or
removing anything these documents already say, ask the user ("How a change
is made" in the root `CLAUDE.md`). Paths here start at the repository's
root, except that a bare file name is in the directory its section is
about.

## `sdk/schema/`

The API's contract, built into the server by `schema.go` and served at
`/v1/openapi.json` and `/v1/realm.schema.json` (`http/contract.go`).

- `openapi.json`: an OpenAPI 3.2 document of every route, its responses, and
  its streams (`itemSchema`), referring to the wire schema beside it; held to
  the routes, methods, and public operations the server serves by
  `http/contract_test.go`, checked as OpenAPI by
  `sdk/typescript/test/openapi.test.ts`, and against a real server's responses
  and events by `sdk/typescript/test/openapi.e2e.test.ts` (`make e2e`).
- `realm.schema.json`: a JSON Schema (draft 2020-12) of the wire types, as
  realm writes them and its writes accept (the root is a chamber; the rest are
  `$defs`), strict where reads are lenient. Held to the Go types (`Schema` for
  constraint keywords), `shape` tables, and the `flagTypes`, `operators`, and
  `lifecycles` realm knows by `pkg/wireschema_test.go`; to
  `sdk/typescript/src/types.ts`, and the conformance cases, by
  `sdk/typescript/test/schema.test.ts`.
- `docs/`: the API reference, one HTML page rendered from both documents
  (`Render`: a strict model of them in `model.go`, put into words in
  `view.go`, the markdown subset descriptions use in `markdown.go`,
  `page.html.tmpl`, `style.css`, whose hash is `StyleHash`).

## `sdk/conformance/`

Cases the Go and TypeScript tests both run:

- `evaluation.json` (evaluation, the rule that serves each flag, and the
  chambers every SDK refuses to read; `pkg/conformance_test.go`,
  `sdk/typescript/test/conformance.test.ts`)
- `subtree.json` (path-template resolution; `pkg/template_test.go`,
  `sdk/typescript/test/subtree.test.ts`)
- `stream.json` (how subtree stream events change the views held;
  `pkg/stream_conformance_test.go`, `sdk/typescript/test/subtree.test.ts`)
- `spans.json` (the span attributes a getter sets; `pkg/spans_test.go`,
  `sdk/typescript/test/spans.test.ts`)
- `constraints.json` (constraint schemas and values; `pkg/schema_test.go`,
  `http/realm-ui/src/utils/constraints.test.ts`)
- `refresh.json` (when an SDK reads, watches, backs off, and polls, and what
  it serves meanwhile, against a scripted server:
  `pkg/refresh_conformance_test.go` on `testing/synctest`'s virtual clock with
  an in-memory transport (`HttpClientConfig.Transport`),
  `sdk/typescript/test/refresh.test.ts` on fake timers)
- `client.json` (what a client does as an application starts, stops, pins,
  subscribes to, and reads it, against a server scripted with `refresh.json`'s responses;
  `pkg/client_conformance_test.go`,
  `sdk/typescript/test/client-conformance.test.ts`)

And one list, not cases: `api.json`, every capability of the clients that
evaluate locally, and what each SDK calls it, or why it has no call for it.
`pkg/api_conformance_test.go` and
`sdk/typescript/test/api-conformance.test.ts` hold it to what each SDK
exports. `docs/design/sdks.md` says how to add to both files.
