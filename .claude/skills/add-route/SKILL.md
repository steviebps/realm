---
name: add-route
description: Every place an HTTP route of realm's server must be added or changed - the router, the OpenAPI document and its tests, the reference page, and the UI's types and fake server. Use when adding a route, a method, a query parameter, a status, a header, or a response shape to the API.
---

# Add or change a route

The OpenAPI document is part of the contract, so the change follows "How a
change is made" in `CLAUDE.md`: the operation is described first, and
`http/contract_test.go` is red until the server serves it. `http/CLAUDE.md`
describes the server's modules and how a handler answers.

1. `sdk/schema/openapi.json`: describe each method, query parameter, status,
   header, and body (by `$ref` into `realm.schema.json` for wire types), a
   stream's events in `itemSchema`, and `security: [{}]` only if it answers
   without credentials (see `publicPaths` in `http/auth.go`).
2. `http/handler.go`: register it in `newRouter`, and list its prefix in
   `routes`, which names its spans. `http/contract_test.go` fails on a route
   or method the document leaves out, and on a route public where the
   document says it is not, or the reverse.
3. `sdk/typescript/test/openapi.e2e.test.ts`: add the operation, as a new
   case (the file is part of the contract, so its existing cases stay as
   they are). Its run (`make e2e`) fails on an operation it never sends.
4. `/v1/docs` shows the change by itself. If the tests of `sdk/schema/docs`
   refuse a keyword, field, or markdown the documents now use, teach the
   renderer to show it (`model.go`, `view.go` there).
5. If the UI reads a new response shape, declare it in
   `http/realm-ui/src/models/response.ts` and list it in `objects` in
   `http/realm-ui/src/models/response.test.ts`.
6. If the UI sends the route, teach `FakeRealm`
   (`http/realm-ui/src/test/server.ts`) to answer it as the server does.
7. Search for an existing route's path: `docs/guide/api.md`,
   `docs/ARCHITECTURE.md`, and the table of who may call what in
   `docs/design/auth.md` list the routes.
