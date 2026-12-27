# CLAUDE.md

Guidance for Claude Code (and other AI agents) working in this repository.

## What realm is

`realm` is a feature-flag / configuration platform written in Go. A single
binary is three things at once:

- **Server** — stores flag definitions and serves them over HTTP at
  `/v1/chambers/…`, with an embedded React UI at `/ui/`.
- **CLI** — `realm server` and `realm client {get,put,list,delete}`.
- **Go SDK** — an importable library (`github.com/steviebps/realm/pkg`) that an
  application embeds to read flags, with a local snapshot refreshed by
  background polling.

**North star:** an open-source LaunchDarkly — immediately sourced feature
flags, served the same everywhere an application runs, with progressive rollout.

**Honest current state:** flags are grouped into hierarchical **chambers** that
inherit from their parents; a parent can **seal** a flag so chambers below it
cannot override it. Each flag has a default value and ordered
**targeting rules** matched against context attributes (tenant, location,
environment, service, semver `version`, `buildSha`, …), each optionally
limited to a **deterministic percentage rollout** and/or a one-off **schedule**
(a time window). A flag's targeting can be **turned off** (its rules move to
`pausedTargeting`, which is never evaluated, so it serves its default). A
flag can carry a `description`, `owner`, and `lifecycle`
(`temporary` | `permanent`), and **constraints**: a JSON Schema subset its
values must satisfy on write, which also binds its definitions in the
chambers below (they may tighten, never loosen). The SDK stays current by
**real-time streaming** (SSE, the default) or
**polling** (every 15 min by default). The server
offers ETag optimistic concurrency, per-chamber change history, and an
attribute catalog (value → label) for the UI; storage includes S3,
Postgres, and etcd, the last two safe for many replicas (writes are
version-checked in the database, and every replica streams every change via
LISTEN/NOTIFY or an etcd watch). Optional
auth: path-scoped read/write **API keys** for SDKs and automation (a key
created with the **catalog** capability may also label catalog values; a
write key may be a **delegate key**, which names the user it acts for in
`X-Realm-On-Behalf-Of`, recorded in history as `onBehalfOf`, the key's
unverified claim), an
optional **admin key** declared in the config (for headless installs; it
manages keys over `/v1/keys`), and optional OIDC / GitHub **sign-in** with
viewer / editor / admin roles for the UI, granted by email, domain, GitHub
organization, or **group** (an OIDC provider's `groupsClaim`, or GitHub
teams, as `<provider>:<group>`), each on every chamber or
only beneath a grant's `paths` (per-path roles; admins are realm-wide),
in the config or as **stored grants** that admins add
and remove at `/v1/grants` and on the UI's Access page (editor or viewer
only; they add to the config's).
Every access change (a key created or revoked, a grant stored or removed,
a config's access settings loaded) is an entry of the **signed access log**
(`/_realm/access/`), hash-chained and signed (ECDSA P-256): realm's API
keys and stored grants are what it says, so someone who can only write the
storage cannot add one; admins read it, repair it after a failed check, and
confirm what a fallback key signed after a rotation, at `/v1/access` and on
the UI's Access page (a banner tells them of a failed check). Every server
of an install shares one **secret** (`auth.secret`, `realm_secret_…`), from
which it derives the key of its cookies and the key that signs the log
(HKDF, `auth/secrets.go`); the config lists only admin keys' hashes
(`adminKeyHashes`), and refers to every secret (`${NAME}`,
`${file:/path}`, `utils.ResolveRef`), refusing one written into it;
`realm generate` makes them.
Browsers use **server-side evaluation** (`POST /v1/evaluate/<path>`, with
public `evaluate` keys) through the **TypeScript SDK** (`sdk/typescript`),
which also evaluates locally for Node services, and renders React pages on
the server with each user's values (`ServerClient.initialState` → a
`BrowserClient`'s `initialState`), hydrating without a mismatch. Reads, evaluations, and
stream events carry the storage revision of the (inherited) chamber
(`X-Realm-Revision`, event `id`), which the SDKs expose (`Realm.Revision(ctx)`,
`revision()`). A multi-tenant service can read or watch every chamber below
a path at once (`?subtree=true`) and pick the chamber for each request from
a **path template** such as `/prod/tenants/{tenantId}/{locationId}/` (the
deepest path with a chamber wins); subtrees are gzipped, and read with one
range read on Postgres, etcd, and boltdb, one listing and reads ten at a
time on S3 and GCS, and one pass on bigcache. Each value a getter of the Go SDK
or the TypeScript `ServerClient` (given a `meter`) returns, and each flag
`POST /v1/evaluate` serves (a stream: its first event, then rule changes),
counts in the OpenTelemetry counter `realm.flag.evaluations`, by `flag`
and `rule` (the serving rule's id, its position `#2`, or `default`; no path,
so path templates add no series),
so an install can compare a rollout's cohort with the rest; the same getters
(the `ServerClient` given a `trace`) set each value on the active span when
it records (`realm.rule.<flag>`, and `realm.flag.<flag>` for boolean and
number flags), so a tool can split a request's outcome by what it was
served. An OpenAPI 3.2 document (`sdk/schema/openapi.json`, served at
`/v1/openapi.json`, and rendered with the wire schema as a reference page,
without scripts, at `/v1/docs`) describes the HTTP API and its streams, and tests hold
it to the server's routes and real responses. **Webhooks** (`server.webhooks`)
call a website when the values at its chamber paths may have changed, so that
it purges the pages it built from them: each write leaves a note in the same
`storage.Update`, and one server, elected by a lease on shared storage, calls
until the website answers `2xx`. Schedules cause no call: the SDKs say when
one next starts or ends (`ValidUntil`), so that a cached page expires then.
Not yet built:
revisioned streams (resume with `Last-Event-ID`, SDKs rejecting stale data);
subtrees in the evaluation endpoint; with
backends other than Postgres and etcd, run one replica. See
`docs/ARCHITECTURE.md`, `docs/design/targeting.md`, `docs/design/auth.md`,
`docs/design/evaluation.md`, `docs/design/subtree.md`,
`docs/design/constraints.md`, `docs/design/monitoring.md`, and
`docs/design/webhooks.md`.

**Open source:** keep consumer- or company-specific names out of code, docs,
examples, and tests; use generic terms (tenant, location, service).

## Domain vocabulary

Read `pkg/rule.go`, `pkg/flag.go`, `pkg/targeting.go`, `pkg/chamber.go`,
`pkg/schema.go`, `pkg/context.go`, `pkg/realm.go` — these define the whole
model.

- **Rule** — a typed value: a `type` (`string` | `number` | `boolean` |
  `custom`) and a `value`. `UnmarshalJSON` strictly validates the value against
  the type. Embedded by `Flag`.
- **Flag** — one flag: a `Rule` (its default) plus ordered `Targeting`.
  `ValueFor(flagKey, ec)` returns the value of the first rule that applies, else
  the default. `UnmarshalJSON` type-checks rule values and rejects the removed
  `overrides`/`rollout` fields. A flag of a type this version does not know
  decodes (kept raw, re-marshaled unchanged) but cannot be served: getters
  return the caller's default with an error, and `Chamber.Evaluate` omits it.
  `PausedTargeting` holds the rules while targeting is turned off: validated
  like `Targeting` but never evaluated, so older SDKs (which ignore the field)
  agree; `ParseChamber` refuses a flag with rules in both.
  `Sealed` keeps chambers below the flag's chamber from overriding it:
  `Lineage.Merge` serves the farthest sealing ancestor's definition and hides
  nearer ones, and the server refuses writes below it that add or change
  the flag (an unchanged definition stored before the seal may stay).
  `Description`, `Owner`, `Lifecycle` are labels. `Constraints` is kept raw
  (`json.RawMessage`, so newer keywords round-trip); `ParseConstraints`
  decodes it into a `Schema`, and `CheckValues` checks the default, targeting,
  and paused values. `ParseChamber` checks both; reads never do.
- **Schema** (`pkg/schema.go`) — the JSON Schema subset of constraints:
  `type`, `enum`, `minimum`, `maximum`, `multipleOf`, `minLength`,
  `maxLength`, `properties`, `required`, `additionalProperties` (bool),
  `items`. `ParseSchema` refuses any other keyword and inconsistent schemas;
  `Validate` returns a `*ValueError` with the path of the refused part. The
  server (`http/constraints.go`) holds every definition to the constraints of
  each parent that defines the flag (`Lineage.Ancestry`), and refuses a
  change of constraints that a definition below breaks (`checkBelow`).
- **TargetingRule** — an optional `ID` (unique within the flag; writes refuse
  `default` and ids starting with `#`, the names `realm.flag.evaluations`
  gives the default and id-less rules), `Clauses` (ANDed), a `Value`, an
  optional `Rollout`, and an optional `Schedule`.
- **Clause** — `{attribute, op, values}`; ops `in`, `notIn`, `startsWith`,
  `semverGte`, `semverLte`. A missing attribute never matches, and neither
  does an operator this version does not know (the clause is kept raw and
  re-marshaled unchanged).
- **Rollout** — `{percentage, bucketBy, seed}`: sticky percentage of matching
  contexts, bucketed on any attribute (default `key`). Not bucketed in → next rule.
- **Schedule** — `{start, end}` RFC 3339 bounds (either optional): the rule
  applies from `start` until `end`, judged by the evaluating host's clock.
  `Chamber.Evaluate` also returns the next schedule bound, so evaluation
  streams know when to re-send.
- **EvaluationContext** — `Key` (the `key` attribute) and `Attributes`
  (`map[string]string`); falls back to process-wide attributes set with
  `WithAttributes` / `WithVersion`. Travels through the request context.
- **Chamber** — a namespace: `map[flagKey]*Flag` (json `rules`), with
  `OverwriteFrom` (PATCH merges; inheritance is `Lineage.Merge`).
  **ChamberEntry** is the immutable read view the SDK evaluates against,
  carrying the process-wide attributes.
- **Realm** — the SDK client object (`NewRealm(WithHttpClient, WithPath |
  WithPathTemplate, WithVersion, WithAttributes, WithPollingInterval,
  WithStreaming, WithLogger)`; `Start`/`Stop`;
  `Bool`/`String`/`Float64`/`CustomValue`; `NewContext` /
  `NewContextWithEvaluation`; `Revision` / `ChamberPath`; `ValidUntil`, when
  a schedule of the chamber next starts or ends, for an application that
  caches what it builds). With
  `WithPathTemplate` it holds a view per path of the subtree at the
  template's root (`pkg/subtree.go`), and `NewContextWithEvaluation` pins the
  view the context resolves to (`pkg/template.go`): the deepest candidate
  path the snapshot holds; `ChamberPath(ctx)` says which. Refresh is either **streaming** (default,
  as in the TypeScript SDK; SSE `GET /v1/chambers/<path>?watch=true`) or
  **polling** (`WithStreaming(false)`),
  in `pkg/refresh.go`: streaming also polls while the stream is down, and
  falls back to polling when the server answers a watch with a chamber.
  Retries back off with jitter, honor `Retry-After`, and wait minutes after
  401/403/404 (both SDKs, as `sdk/conformance/refresh.json` holds them to);
  failures are logged rate-limited. The server pushes changes via
  an in-process **broker** (`http/broker.go`, notified after each write);
  subtree subscriptions also record which paths changed, and resync past
  1,024 of them.
- **Metadata** — ETags, history (`/v1/history/<path>`), and the catalog
  (`/v1/catalog/<attribute>`) live in `http/meta.go` / `http/meta_handlers.go`,
  stored under the reserved `/_realm/` prefix in the chambers' storage
  (`Chambers.Store`). A chamber change is recorded in history in the same
  `storage.Update`: it reads `historyKeys(paths...)`, and `recordRevision`
  returns the history's ops (refusing an index left unread).
- **Principal** (`auth/`) — the caller of a request: an API key (`Access`
  evaluate/read/write, `Path` scope, `Catalog`: may label catalog values,
  `Delegate`: may name the user a chamber write is for, as only delegate
  keys, or anyone with auth off, may; `auth.ParseNamedUser` checks the
  name), the config's admin key (`KindAdminKey`, `RoleAdmin`), a
  signed-in user (`Role` on every chamber, plus the higher roles of
  `Paths`; `RoleAt(path)` combines them; matched by email, domain, GitHub
  organization, or group, the last two read at sign-in, kept in the
  session (only the groups some grant names), and trusted for
  `groupsTTL`), or `auth.Anonymous`
  when the server has no `auth` config. Handlers read it with
  `auth.FromContext(ctx)` and check `CanEvaluate(path)` / `CanRead(path)` /
  `CanWrite(path)` / `CanReadCatalog()` / `CanLabelCatalog()` /
  `CanNameUser()` / `IsAdmin()`;
  whoever may read a chamber may read its lineage (`?inherit=layers`),
  parents included. Keys are kept, hashed, in the signed access log (`AccessLog`,
  `auth/accesslog.go`: entries at `/_realm/access/<seq>/`, each holding the
  hash of the one before and a signature from `auth/signing.go`; a server
  starts from the newest checkpoint, and ignores every entry from the
  first that fails its checks, refusing access changes
  (`ErrAccessChangesRefused`) until a repair; entries a fallback secret's
  key signed wait for an admin's `Confirm`); sessions are encrypted
  cookies; roles are recomputed on every request from the config and the
  stored grants (`Config.rolesFor`: each role in `AccessConfig` takes one
  `Grant` or a list, and a grant's `Paths` limit it; its `Groups`, checked
  by `grantGroups` at startup and when a grant is stored, match only the
  sign-ins of the provider they name; stored grants, `GrantStore` in
  `auth/grants.go`, count only with a signing key, from a view of the log
  read again for a request when older than 5 seconds, and not at all once
  it is 30 seconds old). The UI works out each chamber's
  controls from `/v1/auth/me` in `http/realm-ui/src/utils/access.ts`.

## Architecture map

| Path | Role |
|---|---|
| `main.go` | Entry point → `cmd.Execute()` |
| `cmd/` | Cobra CLI: `root.go`, `server.go`, `config.go`, `client*.go`, `generate.go` (`realm generate secret` / `admin-key` / `webhook-secret`) |
| `pkg/` | Core domain + SDK (package `realm`); the snapshot flag reads evaluate against in `snapshot.go` (`chamberSnapshot` for `WithPath`, `subtreeSnapshot` for `WithPathTemplate`: the only place the two modes differ; both hold their views in a `viewSet`, which owns their lock and version: change them only through its `edit` / `editIf`), refresh in `refresh.go`, `realm.flag.evaluations` and the span attributes of getters in `evaluations.go` (each `ChamberEntry` a Realm builds finds a flag's counters on its first read, and its span attributes on the first a span records, so later reads never allocate), path templates in `template.go` (parse, resolve), subtree reads and streams in `subtree.go` (what each stream event does to the views held is `subtreeSync`, which holds no lock and does no I/O) |
| `pkg/storage/` | `Storage` interface + backends (`file`, `boltdb`, `bigcache`, `gcs`, `s3`, `postgres`, `etcd`; `gcs` and `s3` share the object layout in `bucket.go`) and the `cacheable` wrapper; backends self-register in `StorageOptions`; `chambers.go`: `Chambers`, the one place chambers are read (the backend as `Store`, for writes and metadata, and whether chambers inherit; `View`, `Lineage`, `Layer`, `LineageFrom`, `ViewFrom`, `ReadTree`), reusing unchanged chambers' parses and merged views via `chambers_cache.go`; `open.go`: `Open`, which the server starts from (creates the backend, creates the root chamber, closing the backend if that fails, and returns its `Chambers`); optional `Transactional` / `Watchable` / `Locker` capabilities and `Update` in `txn.go` (callers ask `CanScan`, `ChangeFeed`, `Health` rather than type-asserting), and `Scanner` (every entry below a prefix without listing each level: one range read on `postgres`, `etcd`, `boltdb`; one listing and `Get`s ten at a time on `gcs` and `s3`, shared in `bucket.go`; one pass on `bigcache`; the source's `ScanKeys`, then each key from the cache or else the source, on `cacheable` over a `Scanner`) and `getInOrder` (the `Get`s, in key order) in `scan.go`; `feed.go`: `changeFeed`, the change feed shared by `postgres` and `etcd` (running Watches, restart backoff, staleness, `Health`, the feed age metric, `Close`), each supplying one `feedSession` (LISTEN and catch-up; an etcd watch); `file_{unix,windows,other}.go` hold the file backend's per-platform locking; `subtree.go`: `ListTree` (the paths below a root, capped; one `ScanKeys` on a `Scanner`), the tree walk behind `Chambers.ReadTree` (each view, reading each chamber once, with one `Scan` when it can), `ScanLayers`, `ReadLayers` (`ScanLayers` or a read each) |
| `internal/evaluations/` | The process-wide counters of `realm.flag.evaluations` (by flag and rule) that `pkg` and `http/evaluate.go` add to, observed when the meter provider collects; internal so SDK users cannot add to them. `evaluationstest/` collects them in tests |
| `internal/retry/` | Backoff with jitter, `Retry-After`, and rate-limited failure logs, shared by the Go SDK's refresh and the webhooks' sender |
| `webhooks/` | Webhooks: config (`config.go`), the notes a write leaves and which webhooks hear it (`notes.go`), the message and its Standard Webhooks signature (`message.go`), each webhook's calls (`sender.go`), and the lease that elects the sender on storage servers share (`lease.go`). A nil `*Webhooks` has none and does nothing |
| `client/http.go` | `HttpClient` used by both CLI and SDK (sends `Token` as a bearer API key, and the user a request's context names with `WithOnBehalfOf` as `X-Realm-On-Behalf-Of`, `api.OnBehalfOfHeader`) |
| `auth/` | API keys and stored grants (`grants.go`), the signed access log that keeps them (`accesslog.go`) and its signing key (`signing.go`), the credential formats and what realm derives from `auth.secret` (`secrets.go`), sessions, OIDC / GitHub providers, roles; `authtest/` is a fake OIDC issuer, and known secrets, for tests |
| `sdk/typescript/` | TypeScript SDK: `ServerClient` (local evaluation, a port of `pkg/targeting.go`; what it follows is a `Source` in `src/source.ts`: `ChamberSource` for `path`, `SubtreeSource` for `pathTemplate` via `src/template.ts` and `src/subtree.ts`, as the Go SDK's `pkg/snapshot.go`; `src/validate.ts` refuses the chambers Go's `json.Unmarshal` refuses), `BrowserClient` (server evaluation; `src/storage.ts` caches evaluated values per context for offline start), the `meter` option's `realm.flag.evaluations` in `src/metrics.ts` and the `trace` option's span attributes in `src/spans.ts` (structural OTel types, no dependency), visitor IDs (`src/visitor.ts`: a random key in a first-party cookie for visitors who aren't signed in, read by `serverVisitorId` from a request and `browserVisitorId` from `document.cookie`), and `@steviebps/realm-sdk/react` (`src/react.ts`: provider + hooks over a `BrowserClient`; server rendering and hydration read the client's construction-time `initialState` / `bootstrap`, made by `ServerClient.initialState`) |
| `sdk/schema/` | The API's contract, built into the server by `schema.go` and served at `/v1/openapi.json` and `/v1/realm.schema.json` (`http/contract.go`). `openapi.json`: an OpenAPI 3.2 document of every route, its responses, and its streams (`itemSchema`), referring to the wire schema beside it; held to the routes, methods, and public operations the server serves by `http/contract_test.go`, checked as OpenAPI by `sdk/typescript/test/openapi.test.ts`, and against a real server's responses and events by `test/openapi.e2e.test.ts` (`make e2e`). `realm.schema.json`: a JSON Schema (draft 2020-12) of the wire types, as realm writes them and its writes accept (the root is a chamber; the rest are `$defs`), strict where reads are lenient. Held to the Go types (`Schema` for constraint keywords), `shape` tables, and the `flagTypes`, `operators`, and `lifecycles` realm knows by `pkg/wireschema_test.go`; to `src/types.ts`, and the conformance cases, by `sdk/typescript/test/schema.test.ts`. `docs/`: the API reference, one HTML page rendered from both documents (`Render`: a strict model of them in `model.go`, put into words in `view.go`, the markdown subset descriptions use in `markdown.go`, `page.html.tmpl`, `style.css`, whose hash is `StyleHash`) |
| `sdk/conformance/` | Cases the Go and TypeScript tests both run: `evaluation.json` (evaluation, the rule that serves each flag, and the chambers every SDK refuses to read; `pkg/conformance_test.go`), `subtree.json` (path-template resolution; `pkg/template_test.go`, `test/subtree.test.ts`), `stream.json` (how subtree stream events change the views held; `pkg/stream_conformance_test.go`, `test/subtree.test.ts`), `spans.json` (the span attributes a getter sets; `pkg/spans_test.go`, `test/spans.test.ts`), `constraints.json` (constraint schemas and values; `pkg/schema_test.go`, `http/realm-ui/src/utils/constraints.test.ts`), `refresh.json` (when an SDK reads, watches, backs off, and polls, and what it serves meanwhile, against a scripted server: `pkg/refresh_conformance_test.go` on `testing/synctest`'s virtual clock with an in-memory transport (`HttpClientConfig.Transport`), `test/refresh.test.ts` on fake timers) |
| `http/` | Server handler (`handler.go`), errors and their responses (`errors.go`: `respondErr`, `errorStatus`, `chamberPath`), every other response's status and envelope (`respond.go`: the `handle…` functions, none of which takes a status, and `respondProbe` for the probes), the chamber write module every PUT/PATCH/DELETE goes through (`write.go`: `chamberWriter.Write`, no HTTP in its interface), the chamber read module every read, evaluation, and their streams go through (`read.go`: `chamberReader`; `Read` serves each GET of a chamber that does not stream, as `parseReadQuery` in `readquery.go` reads it, and decides who may see what and be told why a chamber cannot be parsed), constraints across chambers (`constraints.go`), request lifecycle: per-request deadlines, request IDs, access log, panic recovery (`lifecycle.go`), evaluation endpoint and CORS (`evaluate.go`), subtree reads and watches (`subtree.go`), the per-change shared view cache that every stream, and every evaluation with an evaluate key, reads through (`views.go`), the API's contract, `/v1/openapi.json` and `/v1/realm.schema.json`, its reference page `/v1/docs` (rendered once by `sdk/schema/docs`), and the `Link` to it on every API response (`contract.go`), server-sent event streams (`stream.go`: `openStream` owns the order a stream opens in, subscribe before reading and prepare before responding; `StreamDrain` ends them a few at a time at shutdown; `streamEvents` serves a chamber or evaluation stream) and their gzip (`compress.go`: `Accept-Encoding` parsing, a pooled per-batch deflate writer with sync flushes), stream broker (`broker.go`), auth middleware and `/v1/keys` (`auth.go`), request mapping (`agent.go`), UI serving (`ui.go`; files embedded by `assets.go` behind the `ui` build tag, `assets_stub.go` fallback), `realm-ui/` React app (its tests: `src/test/`, see Testing norms) |
| `api/response.go` | Shared HTTP response envelope |
| `trace/otel.go` | OpenTelemetry setup |
| `helper/logging/` | zerolog `TracedLogger` (context-aware, trace-correlated) |
| `utils/` | JSON read/write + path helpers; `ResolveRef`, the `${NAME}` / `${file:/path}` references the config gives secrets as |

## Common commands

Prefer the `Makefile` targets:

```bash
make build        # go build (no UI)
make build-ui     # build React UI, then go build -tags=ui (UI embedded)
make test         # go test ./...
make test-race    # go test -race -count=1 ./...   (CI's gate)
make stress       # repeat one package's tests: PKG=./http RUN=TestName
make lint         # golangci-lint run, then scripts/sleepcheck
make fmt          # gofmt -w
make vet          # go vet ./...
make vuln         # govulncheck ./...   (CI runs it; Go fixes land via go.mod's toolchain line)
make run          # go run . server --dev   (bigcache, port 8080)
make tidy         # go mod tidy
make sdk-test     # lint, typecheck, test, and build the TypeScript SDK
make ui-test      # lint and test the React UI
make e2e          # build, then scripts/e2e.sh against a real server
```

The server needs a config unless in dev mode: `realm server --config ./configs/realm.json`,
`$REALM_CONFIG`, or a default location (`cmd/config.go` `findConfig`). The CLI
reads `$REALM_ADDRESS` / `$REALM_TOKEN`.

## Conventions to follow

- **Logging is context-first.** Use `logging.Ctx(ctx)` and
  `logger.InfoCtx(ctx)` / `ErrorCtx(ctx)` — never the bare `log` package or
  `fmt.Println`. Logs are trace-correlated, and carry the request ID inside
  handlers. A handler answers a request that failed with
  `respondErr(ctx, w, err)` (`http/errors.go`), which adds the reason to the
  request's access log line (`noteFailure`); only server errors (5xx) get an
  error line of their own, so client mistakes never read as errors.
- **Errors map to statuses in one table.** `errorStatus` (`http/errors.go`)
  gives each error its status, and `errorMessage` what the caller may be told
  (never a server error's cause, nor why a chamber the caller may not read
  cannot be parsed). An error a handler or module makes may carry its status
  (`withStatus`, `forbiddenf`, `bodyError`); an error it receives is answered
  with `respondErr` as is, never mapped to a status by hand (add a case to
  the table instead). Chamber routes take their path through `chamberPath`,
  which refuses reserved and invalid paths.
- **Wrap meaningful work in an OTel span:** `ctx, span := tracer.Start(ctx, "…")`.
- **SDK config uses functional options** (`WithX(...) RealmOption`). Extend that
  pattern rather than adding constructor parameters.
- **Writes are strict, reads are lenient.** The server parses chamber writes
  with `realm.ParseChamber`, which rejects unknown fields, operators, and flag
  types at every level (add a new field to its `shape` tables in
  `pkg/chamber.go`, and to `sdk/schema/realm.schema.json`), and names repeated within any object; plain `json.Unmarshal`, which the SDKs and the server's
  reads use, accepts them so older SDKs survive newer servers: an unknown
  operator never matches, and an unknown-type flag cannot be served. Unknown
  operators and types round-trip byte for byte.
- **JSON runs on Go's v2 engine.** Code uses the `encoding/json` API, which
  Go 1.27 implements on `encoding/json/v2`; `pkg` also streams with
  `encoding/json/jsontext` (`checkFields`), so `GOEXPERIMENT=nojsonv2` is not
  supported. Decode each value once: every `json.Unmarshal` a custom
  `UnmarshalJSON` makes of its input rescans it (`Flag.UnmarshalJSON` reads
  a flag in one pass; `BenchmarkChamberUnmarshal`, `BenchmarkParseChamber`).
- **Wire types live in the TypeScript SDK and the wire schema.**
  `sdk/typescript/src/types.ts` declares the JSON the API serves (`Chamber`,
  `Flag`, `TargetingRule`, …), and `sdk/schema/realm.schema.json` describes it
  for any language: change all three (Go, TypeScript, schema) together, or
  the schema tests fail. A field the Go type always writes (no `omitempty`)
  is `required` in the schema and not optional in `types.ts`;
  the UI's `http/realm-ui/src/models/response.ts` re-exports them (type-only,
  so the Docker UI stage copies just that file) and declares only the shapes
  the UI alone reads, each held to its schema in `sdk/schema/openapi.json`
  (properties, which are required, string enums) by `models/response.test.ts`.
  The UI sends every API request through `request` (`src/api.ts`), which
  unwraps the envelope and turns each failure into the error the UI shows
  (or the fallback a caller expects for a status). The UI holds chambers
  without null flags (`withoutNullFlags`), which writes refuse. A stored one still hides its
  parents' definitions, so saving lists each one it removes and what the
  chamber serves instead (`nullFlagsIn`, `diffChambers`).
- **Paths are canonicalized once** (`utils.CanonicalPath`: request paths in
  `logicalPath`, `http/agent.go`; key and grant paths in `auth.scopePath`) and
  never unescaped twice; check `storage.IsReservedPath` on the canonical form.
  A path a caller names (a request's, a key's, a grant's, the CLI's) is
  checked with `storage.ValidateChamberPath`, which refuses `..` and
  whitespace; backends check their keys with `ValidatePath`.
- **Domain types validate in `UnmarshalJSON`.** Values that depend on the
  flag's type (like `TargetingRule.Value`) are type-checked by the owning
  `Flag` via `Rule.assertType`; other types validate their own invariants. Give them json tags so they round-trip through the server
  (the handler just unmarshals → re-marshals; see below).
- **Lineages are built in one place.** `storage.Chambers` reads a chamber
  and the ancestors it consults (`Lineage`, `LineageFrom`); the inherited
  view (`Merge`), `Ancestry` (seals and constraints above), and `Resolve` all
  come from a `Lineage`, so never walk parent paths by hand, and read
  inherited views through `Chambers` (its `Store` holds chambers only as
  written).
- **Chamber writes go through `chamberWriter.Write`** (`http/write.go`),
  never `storage.Update` on a chamber directly from a handler: it also leaves
  the webhooks' notes. An `Update` that leaves notes lists their keys
  (`Notes.Keys`) among those it reads, and puts their ops first.
- **Read-modify-write goes through `storage.Update` / `UpdateJSON`** (never a
  `Get` then `Put`, or a mutex): it version-checks on `Transactional` backends,
  so it stays correct across replicas.
- **Storage backends self-register** in `pkg/storage/storage.go`'s
  `StorageOptions` map via a `StorageCreator` factory. `ValidatePath` rejects
  `..`.
- **Comment only what the code cannot say:** a caller's contract, or the
  reason a competent reader would otherwise misread or "fix" the code.
  Anything else repeats the code, and it is the first thing to go stale.
  - Every exported Go name and package, and every exported TypeScript
    symbol, has a doc comment. It states what the signature cannot: the
    result or effect, errors and sentinels, edge cases (nil, empty), units
    and bounds, cleanup the caller owes, and concurrency beyond the
    language's default. A Go doc comment starts with the name. It restates
    no types, renames no parameters, and does not state Go's defaults (a
    context cancels the call; reads are safe). Test functions need one only
    when their name cannot say what they check.
  - Comment unexported code only when a caller would otherwise read its body,
    or when it holds an invariant, unit, or sentinel that its name and type
    do not show.
  - A doc comment states the contract; how the code works stays in the body.
    There a comment gives only the why: a non-obvious choice, a workaround and
    its issue, the spec followed, an ordering rule, a departure from idiom,
    or another symbol (named) that must change with it. Never narrate the
    lines that follow.
  - Always explain deliberate inaction: a discarded error, an empty case or
    catch, a fall-through, a goroutine whose exit is not obvious.
  - Before explaining code, try to make it need no explanation: a better
    name, a named constant, an extracted function.
  - Don't copy what the code holds (values, lists, control flow) into prose:
    link to it (`[Name]`, `{@link Name}`).
  - Write only claims checked against code you have read. Treat existing
    comments as claims to check, not facts.
  - Fix the comments a change makes wrong, in that change. Re-read the
    comments in and on each changed function, and the type or package doc
    when exported behavior changes. After a rename, a removal, or a changed
    value, search the repository and its docs for the old one.
  - Never write commented-out code, history ("previously…"), dates, bylines,
    or banners; history and the reasoning behind a change go in its commit
    message and PR. A TODO carries an issue link and what will resolve it. A
    `Deprecated:` or `@deprecated` note names the replacement.

## Recipes

- **Add a targeting operator:** add an `Operator` constant in
  `pkg/targeting.go`, list it in `operators`, validate its values in
  `Clause.validate`, match it in `Clause.Matches`, add table cases to `pkg/targeting_test.go`, port it to
  `sdk/typescript/src/evaluate.ts` (matching) and `src/validate.ts` (its values, as `Clause.validate`
  checks them on reads), add cases to
  `sdk/conformance/evaluation.json`, list it in `Operator` in
  `sdk/schema/realm.schema.json` (with a condition on `Clause`'s values, as
  the semver operators have, when it takes values of a form), and add a label in
  `http/realm-ui/src/utils/describe.ts`. No server change is needed —
  `http/handler.go` persists chambers by unmarshaling into `realm.Chamber` and
  re-marshaling, so tagged fields round-trip automatically.
- **Add a constraint keyword:** parse and cross-check it in `parseSchema`
  and check it in `Schema.validate` (`pkg/schema.go`), list it in
  `schemaKeywords` and `typeKeywords`, port both to
  `http/realm-ui/src/utils/constraints.ts`, add cases to
  `sdk/conformance/constraints.json`, add it to `Constraints` in
  `sdk/schema/realm.schema.json` (its `properties`, and the `…Constraints`
  entries of the types it is about), add it to `Schema` in
  `sdk/typescript/src/types.ts` (the UI's `models/response.ts` re-exports the wire types from it),
  and describe it in `docs/design/constraints.md`.
- **Add a storage backend:** implement `storage.Storage`, register it in
  `StorageOptions` (and `SourcableStorageOptions` if it can be a cache source),
  and add it to `backends` in `pkg/storage/backends_test.go`. A
  `Transactional` backend joins `transactionalBackends` in
  `pkg/storage/conformance_test.go`; one that several servers can share
  (`Transactional` and `Watchable`) joins `sharedBackends` there instead, so
  the shared contract tests hold it to what `Update` and the change feed need.
  List its options that never hold a secret in `loggableOption`
  (`cmd/server.go`): the server's debug log masks every other option.
- **Add or change a route:** register it in `newRouter` (`http/handler.go`),
  and describe it in `sdk/schema/openapi.json`: each method, query
  parameter, status, header, and body (by `$ref` into `realm.schema.json`
  for wire types), a stream's events in `itemSchema`, and `security: [{}]`
  only if it answers without credentials (see `publicPaths`).
  `http/contract_test.go` fails on a route or method the document leaves
  out, and on a route public where the document says it is not, or the
  reverse; add the operation to `test/openapi.e2e.test.ts`, whose run fails on
  an operation it never sends. `/v1/docs` shows the change by itself; if
  `sdk/schema/docs`'s tests refuse a keyword, field, or markdown the
  documents now use, teach the renderer to show it (`model.go`, `view.go`).
  If the UI reads a new response shape, declare it in the UI's
  `models/response.ts` and list it in `objects` in `models/response.test.ts`.
  If the UI sends the route, teach `FakeRealm` (`http/realm-ui/src/test/server.ts`)
  to answer it as the server does.
- **Add a CLI subcommand:** add a `*cobra.Command` in `cmd/`, register it in an
  `init()` with `rootCmd.AddCommand(...)`.

## Testing norms

- Standard library `testing` only (no testify/mock). **Table-driven** is the
  norm; use `t.Run(name, …)` for subtests.
- Add `RunParallel` benchmarks for hot evaluation paths (see `pkg/rule_test.go`,
  `pkg/targeting_test.go`); evaluation is allocation-free — keep it that way.
- **Time is the test's.** A test of code that depends on timers, backoff,
  staleness, timeouts, or the order of timestamps runs inside
  `synctest.Test` (`testing/synctest`; see `TestChangeFeedHealth`). In the
  bubble the clock moves only when every goroutine in it is blocked: a
  `time.Sleep` there moves it exactly, and two `time.Now()` calls without
  one return the same time on every OS, as they can on Windows' coarse
  clock.
- **No sleeping to wait, no real-time limits.** Outside a synctest bubble,
  a test never calls `time.Sleep` to wait for something to happen, and
  never asserts how much real time passed: under `-race` on a shared CI
  runner, a sleep overshoots by more than any margin. It waits on a
  channel, an event, or `synctest.Wait`; a timeout that only ends a test
  that would otherwise hang is fine. `make lint` and CI's `lint` job run
  `scripts/sleepcheck`, which refuses a `time.Sleep` or a bare
  `<-time.After` on the real clock unless a `//sleepcheck:allow <reason>`
  comment on its line, or the line above, says why it must be there: a
  fake's latency, a real backend's own clock, or the pause between polls
  of something that reports no event (the deadline decides, never the
  pause). A sleep in a helper (a function or variable of the package's
  tests, or of a file beside them that imports `testing`) is reported
  where each test on the real clock uses the helper, and the comment goes
  there: the reason is the test's, so one comment never speaks for tests
  written later. A comment that allows nothing is itself reported. The
  check reads syntax: it takes a sleep in a method to be on the real
  clock, where one comment speaks for every test that calls the method (so
  a helper that polls is a function); it follows a helper within its
  package only; and it does not see a timer or a `select` with a
  `time.After` case. A test in `pkg` that serves its Realm from a handler
  uses `inMemory` (`pkg/inmemory_test.go`): `net/http`'s own client and
  server over `httptest.NewTestServer`'s network in memory, which, unlike
  a socket, lets a bubble's clock move.
  The TypeScript SDK's tests wait with
  `vi.waitFor` or a promise, or advance a fake clock (`vi.useFakeTimers`);
  its lint refuses a promise that waits on `setTimeout`. It refuses non-null
  assertions too: sources use a type or a guard, and tests
  `defined(value)` (`test/defined.ts`). Before disabling a lint rule on a
  line, run that line to show the rule is wrong there, and give the reason
  in the directive.
- **Wait for the last thing you check.** Before asserting, a test waits for
  the event that comes after everything its assertions read (the stream's
  `synced` event, the log line, the writer's result), never for an earlier
  sign that the work began. A goroutine a test starts reports back over a
  channel, not through `t`, and the test receives that report before it
  returns or cancels the goroutine's context.
- **A test that checks an order sets the keys it sorts by.** When the code
  orders by time, the test sets the times (in a synctest bubble, a sleep
  between the two), never counting on two `time.Now()` calls to differ.
- **Repeat what you add.** Each test a change adds or edits passes
  `make stress` (step 6 of "How a change is made"). `/code-review` (step 4)
  holds a change's tests to these norms.
- The S3 integration test runs only when `REALM_S3_TEST_ENDPOINT` and
  `REALM_S3_TEST_BUCKET` are set (see `pkg/storage/s3_test.go`); the GCS one
  only when `REALM_GCS_TEST_BUCKET` is set (with `STORAGE_EMULATOR_HOST` for
  an emulator; see `pkg/storage/gcs_test.go`). CI's `s3` and `gcs` jobs set
  them. Those variables also add `s3`
  and `gcs` to `backends` (`pkg/storage/backends_test.go`), each test under a
  fresh key prefix that it clears afterwards; `testBucketStorage`
  (`pkg/storage/bucket_test.go`) adds what is particular to buckets.
- Postgres tests (`pkg/storage/postgres*_test.go`) run only when
  `REALM_POSTGRES_TEST_URL` is set; each gets a throwaway schema from
  `pkg/storage/pgtest`. etcd tests (`pkg/storage/etcd_test.go`) run only when
  `REALM_ETCD_TEST_ENDPOINTS` (comma-separated client URLs) is set; each gets
  a throwaway key prefix from `pkg/storage/etcdtest`. The shared contract
  tests (`pkg/storage/conformance_test.go`) and the replica tests
  (`http/replicas_test.go`) run against whichever of the two is set. The
  webhooks' tests (`webhooks/backends_test.go`) run on every backend the
  variables above name.
- Test data is inlined as literals; there is no `testdata/` fixture convention.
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

## What holds each rule

A rule in this file with a row here fails a check when a change breaks it.
A rule without a row is held by review alone. When the same correction is
made twice, give the rule a check and a row, and show the check fail on the
mistake it is for.

| Rule | Check | Runs in |
|---|---|---|
| A Go test does not wait on the real clock | `scripts/sleepcheck` | `make lint` |
| A TypeScript SDK test does not sleep on a timer | ESLint, `sdk/typescript/eslint.config.js` | `make sdk-test` |
| No bare `log`, `log/slog`, `fmt.Print*`, `print`, or `os.Stdout` / `os.Stderr` outside the loggers and `scripts/` | golangci-lint: depguard `logging`, forbidigo | `make lint` |
| No assertion or mock library | golangci-lint: depguard `test-libraries` (a list: a library it does not name passes) | `make lint` |
| Every exported Go name, interface method, and package has a doc comment that starts with the name (what it says is review's) | golangci-lint: revive `exported`, `package-comments` | `make lint` |
| An exception to a check names the check and gives its reason, and one that excuses nothing is reported | nolintlint; sleepcheck; ESLint's `--report-unused-disable-directives` | `make lint`, `make sdk-test`, `make ui-test` |
| In `http/`, a failed request is answered by `respondErr`, and any other through `respond.go`, whose `handle…` functions take no status | golangci-lint: forbidigo, with the files that own a status in `.golangci.yml` and each other place under a `//nolint:forbidigo` with its reason | `make lint` |
| In `http/`, storage changes only in `write.go` (chambers) and `meta.go` (`UpdateJSON` of metadata) | golangci-lint: forbidigo | `make lint` |
| The UI calls the API only through `request` | ESLint, `http/realm-ui/eslint.config.js` | `make ui-test` |
| No non-null assertions in TypeScript | ESLint, both configs | `make sdk-test`, `make ui-test` |
| Go types, `types.ts`, the wire schema, and `openapi.json` agree with each other and with the server | the suites the architecture map's `sdk/schema/` row names | `make test`, `make sdk-test`, `make ui-test`, `make e2e` |
| The SDKs evaluate, resolve, and refresh alike | the cases of `sdk/conformance/`, run by both | `make test`, `make sdk-test` |
| Flag reads do not allocate | `testing.AllocsPerRun` tests in `pkg` and `internal/evaluations`; the `alloc-guard` agent for benchmarks | `make test` |
| Go code is gofmt'd, and `go.mod` is tidy | golangci-lint's formatter; `go mod tidy -diff` | `make lint`; CI's `lint` job |

What the Go checks cannot see: a log line written another way (a writer
handed in from elsewhere), a response whose body says it failed under an
implicit 200, a status written by `auth/`'s sign-in routes or another
package, and a comment that says nothing.

## How a change is made

**The contract** is what realm promises: the documents in
`sdk/conformance/`, `sdk/schema/` (the API's contract), and `docs/design/`,
the shared contract tests (`pkg/storage/conformance_test.go`), and every
test that holds code to them (the architecture map names each suite).
Adding to it is ordinary work. Before changing, skipping, or removing
anything it already says, at any size of change, ask the user, with the
reason.

1. **Size it.** *Small* is a bug fix, a dependency bump, or a change a recipe
   covers: go on. *Large* is a new concept, or a change to what a design doc
   says: write or amend the doc in `docs/design/`. *Medium* is everything
   else: plan in chat (the files, the order, how you will verify it). Go on
   with a medium or large change once the user approves its plan or doc.
2. **Red first.** A bug fix starts from a test that goes red on the bug. New
   behavior the contract covers starts from its new cases (conformance
   cases, schema, `openapi.json` operations), red in every suite that runs
   them.
3. **Code until green.** When the code disproves part of the plan (a
   file:line, a failing test), amend only that part; if the amendment
   changes the scope, ask first. When the same failure survives two fixes,
   stop and bring the user what each attempt showed.
4. **Review** a medium or large change with `/code-review`, and fix each
   finding, with a test when the fix changes behavior, or say in the PR
   why not. The review holds the change's tests to the Testing norms on
   time, waiting, and order.
5. **Simplify** every change, of any size, with `/simplify`, after the
   review's fixes.
6. **Verify**, after the review's fixes and the simplify pass:
   `make test-race` and `make lint` for a Go change, and
   `make stress PKG=… RUN=…` for each package whose tests it adds or edits;
   `make sdk-test` or `make ui-test` when the change reaches the TypeScript
   SDK or the UI;
   `make e2e` for a change to evaluation, the HTTP API, the CLI, or an
   SDK, and when it does not exercise the new behavior, exercise that by
   hand against `make run`. Run the checks that apply in two groups, side
   by side within a group except where noted:
   - `make test-race` and `make lint`, to completion: they walk every
     directory, and fail if an `npm ci` is replacing a `node_modules`
     meanwhile;
   - then `make ui-test`; the `make stress` runs, one after another; and
     `make sdk-test`, then `make e2e` (in that order, because both reinstall
     `sdk/typescript`'s modules).

   After a hot-path change, run the `alloc-guard` agent last, on its own.
7. **Describe the PR**: what changed and how it was verified; each existing
   test or contract case it changed, and why; and, for a medium or large
   change, *Changed from the plan*: each amendment with its evidence.
