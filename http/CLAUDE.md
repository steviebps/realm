# http

What a change in `http/` needs beyond the root `CLAUDE.md`. Paths here are
relative to `http/` unless they start at the repository's root. To add or
change a route, use the `add-route` skill. The UI in `realm-ui/` has its own
`CLAUDE.md`.

## What is here

- `handler.go`: the server handler
- `errors.go`: errors and their responses (`respondErr`, `errorStatus`,
  `chamberPath`)
- `respond.go`: every other response's status and envelope (the `handle…`
  functions, none of which takes a status, and `respondProbe` for the probes)
- `write.go`: the chamber write module every POST/PATCH/DELETE of a chamber
  goes through (`chamberWriter.Write`, no HTTP in its interface)
- `read.go`: the chamber read module every read, evaluation, and their streams
  go through (`chamberReader`; `Read` serves each GET of a chamber that
  neither streams nor reads a subtree, as `parseReadQuery` in `readquery.go`
  reads it, and decides who may see what and be told why a chamber cannot be
  parsed)
- `constraints.go`: constraints across chambers
- `layers.go`: the response of `?inherit=layers`
- `lifecycle.go`: request lifecycle: per-request deadlines, request IDs,
  access log, panic recovery
- `evaluate.go`: evaluation endpoint and CORS
- `subtree.go`: subtree reads and watches
- `resume.go`: resuming a subtree stream from its client's position
- `views.go`: the per-change shared view cache that every stream, and every
  evaluation with an evaluate key, reads through; each view holds what the
  streams of each kind send of it, encoded once
- `contract.go`: the API's contract, `/v1/openapi.json` and
  `/v1/realm.schema.json`, its reference page `/v1/docs` (rendered once by
  `sdk/schema/docs`), and the `Link` to it on every API response
- `stream.go`: server-sent event streams (`openStream` owns the order a stream
  opens in, subscribe before reading and prepare before responding;
  `StreamDrain` ends them a few at a time at shutdown; `streamEvents` serves a
  chamber or evaluation stream)
- `compress.go`: their gzip (`Accept-Encoding` parsing, a pooled per-batch
  deflate writer with sync flushes)
- `broker.go`: stream broker
- `auth.go`: auth middleware, `/v1/auth/me`, `/v1/keys`, `/v1/grants`, and
  `/v1/access`
- `agent.go`: request mapping
- `ui.go`: UI serving (files embedded by `assets.go` behind the `ui` build
  tag, `assets_stub.go` fallback)
- `realm-ui/`: the React app, which has its own `CLAUDE.md`

## Domain vocabulary

- **Metadata** — ETags, history (`/v1/history/<path>`), and the catalog
  (`/v1/catalog/<attribute>`) live in `http/meta.go` / `http/meta_handlers.go`,
  stored under the reserved `/_realm/` prefix in the chambers' storage
  (`Chambers.Store`). A chamber change is recorded in history in the same
  `storage.Update`: it reads `historyKeys(paths...)`, and `recordRevision`
  returns the history's ops (refusing an index left unread).

## Conventions

- **Failures are answered in one place.** A handler answers a request that
  failed with `respondErr(ctx, w, err)` (`http/errors.go`), which adds the
  reason to the request's access log line (`noteFailure`); only server errors
  (5xx) get an error line of their own, so client mistakes never read as
  errors.
- **Errors map to statuses in one table.** `errorStatus` (`http/errors.go`)
  gives each error its status, and `errorMessage` what the caller may be told
  (never a server error's cause, nor why a chamber the caller may not read
  cannot be parsed). An error a handler or module makes may carry its status
  (`withStatus`, `forbiddenf`, `bodyError`); an error it receives is answered
  with `respondErr` as is, never mapped to a status by hand (add a case to
  the table instead). Chamber routes take their path through `chamberPath`,
  which refuses reserved and invalid paths.
- **Chamber writes go through `chamberWriter.Write`** (`http/write.go`),
  never `storage.Update` on a chamber directly from a handler: it also leaves
  the webhooks' notes. An `Update` that leaves notes lists their keys
  (`Notes.Keys`) among those it reads, and puts their ops first.
- **A handler asks the principal.** It reads the caller with
  `auth.FromContext(ctx)` and checks what the route needs (`CanRead(path)`,
  `CanWrite(path)`, `IsAdmin()`, and the others `auth/CLAUDE.md` lists)
  before it reads anything, so that a caller out of scope learns nothing
  about what exists. `handleHistory` (`meta_handlers.go`) shows the order
  for a route that takes a chamber path: refuse other methods with
  `errMethodNotAllowed`, take the path through `chamberPath`, ask the
  principal, read, and answer with a `handle…` function.
