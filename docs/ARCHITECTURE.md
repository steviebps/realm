# Architecture

`realm` is a feature-flag / configuration platform. A single Go binary is a
**server**, a **CLI**, and an importable **Go SDK**. This document says what is
built, and explains the data model, how a value is resolved, how a request
flows through the system, and where the project sits relative to its
"open-source LaunchDarkly" goal.

## What is built

- **Flags and chambers.** Flags are grouped into hierarchical **chambers**
  that inherit from their parents; a parent can **seal** a flag so chambers
  below it cannot override it. Each flag has a default value and ordered
  **targeting rules** matched against context attributes (tenant, location,
  environment, service, semver `version`, `buildSha`, …), each optionally
  limited to a **deterministic percentage rollout** and/or a one-off
  **schedule** (a time window). A flag's targeting can be **turned off** (its
  rules move to `pausedTargeting`, which is never evaluated, so it serves its
  default). A flag can carry a `description`, `owner`, and `lifecycle`
  (`temporary` | `permanent`), and **constraints**: a JSON Schema subset its
  values must satisfy on write, which also binds its definitions in the
  chambers below (they may tighten, never loosen).
- **Staying current.** The SDK stays current by **real-time streaming** (SSE,
  the default) or **polling** (every 15 min by default).
- **Server and storage.** The server offers ETag optimistic concurrency,
  per-chamber change history, and an attribute catalog (value → label) for the
  UI; storage includes S3, Postgres, and etcd, the last two safe for many
  replicas (writes are version-checked in the database, and every replica
  streams every change via LISTEN/NOTIFY or an etcd watch).
- **Auth, which is optional.** Path-scoped read/write **API keys** for SDKs
  and automation (a key created with the **catalog** capability may also label
  catalog values; a write key may be a **delegate key**, which names the user
  it acts for in `X-Realm-On-Behalf-Of`, recorded in history as `onBehalfOf`,
  the key's unverified claim), optional **admin keys**, whose hashes the
  config lists (for headless installs; they may do anything an admin may), and
  optional OIDC / GitHub **sign-in** with viewer / editor / admin roles for
  the UI, granted by email, domain, GitHub organization, or **group** (an OIDC
  provider's `groupsClaim`, or GitHub teams, as `<provider>:<group>`), each on
  every chamber or only beneath a grant's `paths` (per-path roles; admins are
  realm-wide), in the config or as **stored grants** that admins add and
  remove at `/v1/grants` and on the UI's Access page (editor or viewer only;
  they add to the config's).
- **The access log and secrets.** Every access change (a key created or
  revoked, a grant stored or removed, a config's access settings loaded) is an
  entry of the **signed access log** (`/_realm/access/`), hash-chained and
  signed (ECDSA P-256): realm's API keys and stored grants are what it says,
  so someone who can only write the storage cannot add one; admins read it,
  repair it after a failed check, and confirm what a fallback key signed after
  a rotation, at `/v1/access` and on the UI's Access page (a banner on chamber
  pages tells them of a failed check). Every server of an install shares one **secret**
  (`auth.secret`, `realm_secret_…`), from which it derives the key of its
  cookies and the key that signs the log (HKDF, `auth/secrets.go`); the config
  lists only admin keys' hashes (`adminKeyHashes`), and refers to every secret
  (`${NAME}`, `${file:/path}`, `utils.ResolveRef`), refusing one written into
  it; `realm generate` makes them.
- **Evaluation for browsers.** Browsers use **server-side evaluation** (`POST
  /v1/evaluate/<path>`, with public `evaluate` keys) through the **TypeScript
  SDK** (`sdk/typescript`), which also evaluates locally for Node services,
  and renders React pages on the server with each user's values
  (`ServerClient.initialState` → a `BrowserClient`'s `initialState`),
  hydrating without a mismatch.
- **Revisions.** Reads, evaluations, and stream events carry the storage
  revision of the (inherited) chamber (`X-Realm-Revision`, event `id`), which
  the SDKs expose (`Realm.Revision(ctx)`, `revision()`).
- **Subtrees and path templates.** A multi-tenant service can read or watch
  every chamber below a path at once (`?subtree=true`) and pick the chamber
  for each request from a **path template** such as
  `/prod/tenants/{tenantId}/{locationId}/` (the deepest path with a chamber
  wins); subtrees are gzipped, and read with one range read on Postgres, etcd,
  and boltdb, one listing and reads several at a time on S3 and GCS, and one pass
  on bigcache. On Postgres and etcd, a client that reconnects to a subtree's
  stream, on any replica, **resumes** it: it sends back its **position**, and
  is sent only what changed.
- **Monitoring.** Each value a getter of the Go SDK or the TypeScript
  `ServerClient` (given a `meter`) returns, and each flag `POST /v1/evaluate`
  serves (a stream: its first event, then rule changes), counts in the
  OpenTelemetry counter `realm.flag.evaluations`, by `flag` and `rule` (the
  serving rule's id, its position `#2`, or `default`; no path, so path
  templates add no series), so an install can compare a rollout's cohort with
  the rest; the same getters (the `ServerClient` given a `trace`) set each
  value on the active span when it records (`realm.rule.<flag>`, and
  `realm.flag.<flag>` for boolean and number flags), so a tool can split a
  request's outcome by what it was served.
- **The API's contract.** An OpenAPI 3.2 document (`sdk/schema/openapi.json`,
  served at `/v1/openapi.json`, and rendered with the wire schema as a
  reference page, without scripts, at `/v1/docs`) describes the HTTP API and
  its streams, and tests hold it to the server's routes and real responses.
- **Webhooks** (`server.webhooks`) call a website when the values at its
  chamber paths may have changed, so that it purges the pages it built from
  them: each write leaves a note in the same `storage.Update`, and one server,
  elected by a lease on shared storage, calls until the website answers `2xx`.
  Schedules cause no call: the SDKs say when one next starts or ends
  (`ValidUntil`), so that a cached page expires then.

**Not yet built:** subtrees in the evaluation endpoint; with backends other
than Postgres and etcd, run one replica, and streams do not resume.

Each feature's design is in `design/`: [targeting](design/targeting.md),
[auth](design/auth.md), [evaluation](design/evaluation.md),
[subtree](design/subtree.md), [constraints](design/constraints.md),
[monitoring](design/monitoring.md), [webhooks](design/webhooks.md), and
[the SDKs](design/sdks.md). What they have in common, and which side realm
takes when two goals conflict, is in [principles](design/principles.md).

## Data model

Flags are stored as JSON and modeled by a few nested types in `pkg/`:

```
Chamber                        // a group of flags: map[flagKey] -> Flag   (json "rules")
└── Flag                       // one flag: { type, value } + ordered targeting
    └── Targeting []TargetingRule
        ├── Clauses []Clause   // ANDed: { attribute, op, values }
        ├── Value              // served when the rule applies
        ├── Rollout *Rollout   // optional: { percentage, bucketBy, seed }
        └── Schedule *Schedule // optional: { start, end } (RFC 3339)
```

- **`Rule`** (`pkg/rule.go`) — a typed value: `type` and `value`.
  `UnmarshalJSON` strictly validates the value against the declared type
  (`assertType`). It is embedded by `Flag`.
- **`Flag`** (`pkg/flag.go`) — a default value plus ordered `targeting` rules.
  `UnmarshalJSON` type-checks every rule value against the flag type and
  rejects the removed `overrides`/`rollout` fields with migration guidance.
  It also says what it is for (`description`, `owner`, `lifecycle`) and may
  restrict its values with `constraints`, a JSON Schema subset (`Schema` in
  `pkg/schema.go`) that `ParseChamber` checks on writes and reads ignore
  ([design/constraints.md](design/constraints.md)).
- **`TargetingRule` / `Clause` / `Rollout` / `Schedule`** (`pkg/targeting.go`)
  — a rule applies while its schedule (if any) is in effect, when all its
  clauses match the evaluation context and, if it has a rollout, the context
  buckets in. Operators: `in`, `notIn`, `startsWith`,
  `semverGte`, `semverLte`.
- **`Chamber`** (`pkg/chamber.go`) — `map[string]*Flag` plus `OverwriteFrom`
  (PATCH merges); inheritance is `storage.Lineage.Merge`.
  **`ChamberEntry`** is the immutable read view the SDK evaluates against; it
  carries the process-wide attributes from `WithAttributes`/`WithVersion`.

Reading a chamber (`json.Unmarshal` into `Chamber`, as the SDKs and the
server's reads do) refuses one whose flag breaks these types' invariants: a
value of another type than its flag's, a null value (but a custom flag's
targeting value), a clause without an attribute or values, a semver clause
without exactly one valid version, a rollout percentage outside [0, 100], a
schedule without a bound, out of order, not RFC 3339 to the millisecond, or
with a time zone offset of 24 hours or more, duplicate rule ids, or a
removed field. One such flag refuses the whole chamber. A flag of an
unknown type and a clause with an unknown operator are not errors: they are kept as they were read and never served or matched, so
older SDKs survive newer servers. The TypeScript SDK refuses exactly the same
chambers (`sdk/typescript/src/validate.ts`); `sdk/conformance/evaluation.json`
lists them under `refused`, and both SDKs' tests run it. Both read a null
among a clause's values as `""`. One difference remains, which a realm
server never shows: `encoding/json` matches field names in any case
(`"Type"` for `type`), and TypeScript matches them exactly; the server
writes every chamber with the names as documented, so only a chamber built
by hand reads differently. Writes (`ParseChamber`) refuse more: unknown
fields, types, operators, and lifecycles, and constraint violations.

`sdk/schema/realm.schema.json` is a JSON Schema (draft 2020-12) of these
types as the server writes them and its writes accept: a chamber at its
root, and the flag, targeting rule, clause, rollout, schedule, constraints,
evaluation context, and evaluated flags under `$defs`, for editors,
validators, and an SDK in another language to start from. It is strict
where reads are lenient, so a chamber a newer server sends can fail it and
still be read. Writes check what no schema can say, too: targeting rule ids
are unique within a flag, a schedule ends after it starts, a number fits a
64-bit float, a flag's values satisfy its constraints and those of the flag
in each chamber above, a constraints schema's bounds and enum agree with
each other, and writes below a sealed flag leave it alone.
`pkg/wireschema_test.go` holds it to the Go types, and
`sdk/typescript/test/schema.test.ts` to the TypeScript types and to the
cases in `sdk/conformance`.

`sdk/schema/openapi.json` is an OpenAPI 3.2 document of the HTTP API: each
route, method, query parameter, status, and header, with bodies by
reference to the wire schema (`realm.schema.json#/$defs/…`, beside it), and
the server-sent event streams as OpenAPI 3.2 describes them (`itemSchema`: an
item per event, its `data` described by `contentSchema`). The server serves
both, built into the binary (package `sdk/schema`), at `/v1/openapi.json`
and `/v1/realm.schema.json`, without credentials, and every API response
links to the document (`Link: </v1/openapi.json>; rel="describedby"`). The
document is held to the server three ways: `http/contract_test.go` checks
that every route the server registers (`newRouter` records them) is in it,
that the server answers each method it gives a path and refuses the rest,
and that exactly the operations it makes public (`security: [{}]`) answer
without credentials on a server with auth (`publicPaths` are prefixes, so a
route added beneath one would be public too); `sdk/typescript/test/openapi.test.ts` checks that it is a valid
OpenAPI 3.2 document whose references resolve; and the end-to-end run
(`scripts/e2e.sh`, `test/openapi.e2e.test.ts`) sends every operation it
describes to a real server, with and without auth, and checks each response
and stream event against it (`test/contract.ts`).

Every server also shows the two documents as a public API reference at
`/v1/docs`: one HTML page, without scripts, that `sdk/schema/docs` renders
from them once (`http/contract.go`), so it is always this server's contract.
It shows every operation (parameters, bodies, responses, each stream's events,
and a `curl` command) and every type, the wire schema's conditions put into
words ("when `type` is `"string"`: …"). The renderer is strict: a keyword,
field, or bit of markdown it cannot show fails its tests rather than going
missing from the page. The page's policy allows its one style element (by
hash) and nothing else.

The design rationale is in [design/targeting.md](design/targeting.md).

### Value resolution

`Flag.ValueFor(flagKey, ec)` (`pkg/flag.go`):

```
for rule in flag.targeting (in order):
    if rule.schedule includes now and all clauses match
        and rule.rollout includes ec: return rule.value
return flag.value
```

A clause on an attribute the context does not carry never matches (including
`notIn`). A rule whose rollout excludes the context falls through to the next
rule. Rules in `pausedTargeting` (a flag whose targeting is turned off) are
never evaluated, so the flag serves its default to every context.

An **`EvaluationContext`** (`pkg/context.go`) carries `Key` (exposed as the
`key` attribute) and `Attributes`. Lookups fall back to the process-wide
attributes configured on the SDK, so deployment facts (`environment`,
`service`, `version`, `buildSha`) are set once while subject facts
(`tenantId`, `locationId`) travel per request via
`Realm.NewContextWithEvaluation`. Evaluation is allocation-free (about 0.3 µs on
one server core for a flag with a 200-value clause and a rollout rule).

### Deterministic bucketing

`bucket(seed, value)` (`pkg/targeting.go`) hashes `"<seed>.<value>"` with
SHA-1, takes the leading 60 bits, and normalizes to `[0,100)` — the
LaunchDarkly-style algorithm. The bucketed value is the rollout's `bucketBy`
attribute (default `key`), so bucketing by `locationId` rolls out to whole
locations at once. `seed` defaults to the flag key.

## Request flow

```
realm client … ┐
Go SDK (Realm)  ┼─► client.HttpClient ─► HTTP /v1/chambers/<path> ─► http.Handler ─► Storage
                ┘        (OTel headers)         (GET/POST/PATCH/DELETE/LIST)
```

- **`client/http.go`** — the `HttpClient` used by both the CLI and the SDK;
  injects OpenTelemetry trace-propagation headers.
- **`http/handler.go` + `http/agent.go`** — map HTTP methods to operations
  (`GET`→get/list, `POST`→put, `PATCH`→patch-merge via `OverwriteFrom`,
  `DELETE`→delete). `GET ?inherit=false` returns the chamber as stored,
  without inherited flags (editors use this). `GET ?inherit=layers`
  (`http/layers.go`) returns the lineage the inherited view is built from
  (`storage.Chambers.Lineage`): the chamber, each parent chamber it consults, which
  of them serves each flag, which flags a parent seals (`sealedBy`), and the
  definitions those seals hide (`hidden`); the UI uses it to show where each
  flag comes from and which flags override a parent's, and edits the
  chamber's own layer from it. The UI's editing logic (proposing a change,
  saving it against the ETag, re-applying it after a conflict and naming the
  flags it would overwrite, what each row allows) is the pure
  `http/realm-ui/src/utils/chamberSession.ts`, which `ChamberView` drives.
- **Subtree reads** — `GET ?subtree=true` (`http/subtree.go`) returns the
  inherited view of the path and of every chamber below it, root first and
  parents before children, so a service can serve many tenants or locations
  from one read. `storage.ListStored` lists the paths below the root (refused
  with 413 beyond `HandlerConfig.MaxSubtreeChambers`, default 10,000, before
  anything is written); `Chambers.ReadTree` then reads each chamber once,
  keeping only those above the root and along the path being walked, and
  merges each view in memory (the same `Lineage.Merge` a plain read uses). On a backend that is a **`Scanner`**,
  the listing is one `ScanKeys` and the chambers below the root come from one
  `Scan`: a 500-chamber subtree on localhost Postgres takes 4 storage calls
  and about 10 ms, against 1,004 calls and 96 ms read path by path. What it
  costs on each backend is in [the
  design](design/subtree.md#cost-of-a-write-high-in-the-tree).
  The response is written as it is read, so a failure partway through
  ends the body early and the client retries. When the request's
  `Accept-Encoding` allows gzip, the body is gzipped (`http/compress.go`; see
  Real-time updates for how). A view that cannot be built is
  an entry with an `error` rather than a failed response. A missing root is
  never a 404: its entry is the view built from its ancestors. Reading needs
  `CanRead` on the root only. The wire format is in
  [design/subtree.md](design/subtree.md).
- **Reads** — chamber reads, evaluations, and their streams go through one
  module, `chamberReader` (`http/read.go`). A GET of a chamber is parsed
  once into a `readQuery` (`parseReadQuery`, `http/readquery.go`: the path, a
  mode — inherited, stored, layers, list, or subtree — and whether it
  streams), which refuses the combinations no route serves; `Read` serves
  every mode that does not stream, returning the data, ETag, and revision,
  or an error (see Errors below). Reading a chamber needs `CanRead`
  on its path only: its inherited view includes flags from parents the caller
  may not read, as a key scoped to one chamber must receive what it inherits,
  and so does its lineage (`?inherit=layers`, each parent's own flags), what
  the chamber is built from. Why a chamber cannot be parsed (a 500, a subtree
  entry's `error`, or a layer's) is told only to callers who may read that
  chamber (`mayKnowWhy`); others get the bare status, "a chamber it inherits
  from cannot be parsed", or, of a layer, "the chamber cannot be parsed".
  Ordinary requests read storage directly; streams, and evaluations with an
  evaluate key (which cannot write, so has no write of its own to see),
  share reads (`sharedViews`).
- **Writes** — every POST, PATCH, and DELETE of a chamber goes through one module,
  `chamberWriter.Write` (`http/write.go`), which takes the path, operation,
  body, preconditions, and actor as values; the handler only turns a request
  into those and answers its errors (see Errors below). It reads
  the chamber's lineage once (`Chambers.LineageForUpdate`), refuses a POST or
  PATCH below a chamber that cannot be parsed with 409 naming it (reads below
  it fail too; a DELETE goes through), checks seals and constraints, records history in the same `Update`,
  and announces the change to the broker.
- **Webhooks** (`webhooks/`) — for each webhook that hears the changed path,
  the same `Update` also leaves a note, `/_realm/webhooks/notes/<name>/<path>/`.
  One server sends them (`sender.go`): on `postgres` and `etcd`, the replica
  that holds the lease (`lease.go`). Refer to
  [the design](design/webhooks.md).
- **Errors** — every handler answers a request that failed the same way,
  `respondErr` (`http/errors.go`). One table, `errorStatus`, gives each
  error its status: the status an error was given where it was made
  (`withStatus`; refusals are `forbiddenf`, unreadable bodies `bodyError`),
  else by kind (a deadline that passed is a 503), else 500. A server error
  that only the client's leaving caused is recorded as a 499
  (`recordedStatus`). A POST or PATCH below a chamber that cannot be parsed is a 409,
  which `chamberWriter.Write` gives it; a read is a 500. What the caller is told is `errorMessage`'s: a
  server error says only its status (save a 503, and a chamber that cannot
  be parsed), and why a chamber cannot be parsed is told only to callers
  who may read it (`mayKnowWhy`); others are told only that one cannot be,
  or the bare status of a 500. Chamber,
  evaluation, and history routes take their path through `chamberPath`,
  which refuses reserved paths, and those `storage.ValidateChamberPath`
  refuses, with 400.
- **Sealed flags** — a POST or PATCH that adds a flag a parent seals, or
  changes the chamber's stored definition of one, is refused with 400 naming
  the parent (`writeGuard.check` in `http/write.go`, from
  `Lineage.Ancestry`). A definition stored before the seal may stay
  as it is, so the chamber stays editable. The seals are read before the
  write rather than inside its `Update`: `Lineage.Merge` is what enforces
  them, so a seal that lands during a write still hides what it stores.
- **Constraints** — a flag's `constraints` bind its definitions below the
  chamber too (`http/constraints.go`). A POST or PATCH that adds or changes a
  flag is refused with 400 when its type or values break the constraints of
  any parent's definition (read with the seals, in one pass:
  `Lineage.Ancestry`). A write that adds or changes constraints (judged by
  JSON value, so reordering is no change) is checked against the chambers
  above first, then reads the chambers below (`checkBelow`: `ListTree`, then
  `ReadLayers`) and is refused, naming them, when any serves a definition
  they refuse; each is judged by the lineage it would have with the write
  stored, so definitions a seal hides are skipped. A write that lifts a seal
  (`liftedSeals`), a DELETE included, scans the same way, and is refused when
  a definition it uncovers breaks the constraints of any chamber above it.
  Within the write's `Update` the server checks that the constraints it
  changes and the seals it lifts are those it scanned for, and answers 409
  otherwise. See [design/constraints.md](design/constraints.md).
- **Safe editing** — `GET ?inherit=false` and `GET ?inherit=layers` return an
  `ETag` of the chamber as stored at its path (the inherited view carries
  none); the layers view's comes from the same read as its layers, so the UI
  loads a chamber, its lineage, and the ETag it saves against at once; writes honor `If-Match` / `If-None-Match: *` and return `412` on
  mismatch, checked within the write's `storage.Update` (`http/write.go`). Every write is
  appended to history with the authenticated caller as the actor (or, when
  auth is off, the self-reported `X-Realm-Actor` header), and, when a
  delegate key names one (`X-Realm-On-Behalf-Of`), the user it acted for as
  `onBehalfOf`.
- **Auth** (`auth/`, `http/auth.go`) — optional. `withPrincipal` identifies
  each request's caller (an API key bearer token, a UI session cookie, or
  `auth.Anonymous` when auth is off); handlers check `CanRead` / `CanWrite`
  on the chamber path, `IsAdmin` for keys, stored grants, and the access log,
  and for the catalog
  `CanReadCatalog`, `CanLabelCatalog` (labeling values, which keys created
  with the catalog capability may do), or `IsAdmin`. A signed-in
  user's role can differ by path: grants with `paths` raise it on the
  chambers beneath them (`Principal.RoleAt`). Grants come from the config
  and from the access log, where admins store them (`/v1/grants`). See `docs/design/auth.md`.
- **Metadata endpoints** (`http/meta_handlers.go`) — `GET /v1/history/<path>`
  (and `?revision=N`) and `/v1/catalog[/<attribute>]`, the application-supplied
  map of attribute values to human-readable labels used by the UI. Metadata is
  stored under the reserved `/_realm/` prefix in the chambers' storage
  (`Chambers.Store`); chamber APIs reject and hide that prefix. Cross-cutting: per-request timeout, OTel spans/metrics,
  `no-store` cache header (but `no-cache` with an ETag for the contract and
  `/v1/docs`, and a year for the UI's content-hashed assets),
  `X-Realm-Hostname` (only with `hostnameHeader`).
- **Persistence note:** POST/PATCH unmarshal the body into a `realm.Chamber` and
  re-marshal it before storing. Any json-tagged field on the domain types
  (including `Rollout`) therefore round-trips through the server automatically —
  new rule capabilities need **no** handler changes.

The SDK (`pkg/realm.go`) fetches the chamber at its configured path on `Start`
and then keeps it current, swapping the immutable `ChamberEntry` snapshot under a
mutex. Reads (`Bool`/`String`/`Float64`/`CustomValue`) pull the snapshot (and any
`EvaluationContext`) from the request context. Two refresh modes:

- **Streaming (default, as in the TypeScript SDK)** — hold an SSE connection open and apply
  changes as the server pushes them ("immediately sourced"). The SDK reconnects
  with capped exponential backoff and **falls back to polling** if the server
  answers the watch with the chamber itself, as one that predates streaming does.
- **Polling (`WithStreaming(false)`)** — refetch on a ticker (`DefaultPollingInterval = 15m`).

`Realm.Subscribe` tells an application when the flags it reads change. Each
view keeps a digest of its rules, so a chamber sent again after a reconnect
replaces the snapshot without telling anyone ([design](design/sdks.md#changes)).

**Path templates.** Instead of one path, the SDK can take a template whose
segments may be placeholders named after attributes
(`WithPathTemplate("/prod/tenants/{tenantId}/{locationId}/")`, parsed in
`pkg/template.go`; `pathTemplate` in the TypeScript `ServerClient`). It then
reads, or watches, the subtree at the template's root (its literal prefix,
`/prod/tenants/`) and holds a map of views by path (`pkg/subtree.go`) in place
of the single `ChamberEntry`. Each request gets the view of the deepest path
the snapshot holds a view for, filling placeholders in order from the
evaluation context: a location without a chamber gets its tenant's view, and a
tenant without one the root's. `NewContextWithEvaluation` resolves once and
pins that view to the context, so flag reads stay allocation-free;
`Realm.ChamberPath(ctx)` (`chamberPath(context)` in TypeScript) reports which
path a request landed on, since a mistyped attribute falls back silently.
Both SDKs refuse a subtree read without the root's view, read entry paths in
canonical form, and retry a server that answers a subtree read with something
else (one that predates subtrees) after minutes, as after a 404. Both SDKs run
the resolution cases in `sdk/conformance/subtree.json`.

### Real-time updates (SSE)

`GET /v1/chambers/<path>?watch=true` returns a `text/event-stream` that emits an
`event: chamber` with the current chamber immediately, then again on every
change, plus periodic heartbeat comments. On the server, an in-process **broker**
(`http/broker.go`) is notified of each write (`Put`/`Patch`/`Delete`) and
wakes watchers whose path is at or below the changed path (prefix match), so an
inherited parent change refreshes child watchers. The watch request bypasses the
per-request timeout; it sends the view a normal read returns, encoded the same
way. A write wakes every stream below it at once, so chamber, evaluation, and
subtree streams all share their reads through the same cache (`sharedViews`,
keyed by the broker's generation, so a stream woken by a change never gets a
read begun before it; see Subtree watches). They share what a
view encodes to as well (`builtView`): chamber and subtree streams send events built
once per change, and an evaluation stream puts its event together from each
flag's JSON, encoded once for each rule that serves it (`realm.Evaluator`,
`pkg/evaluator.go`). A stream keeps a hash of what it last sent, never the
payload, so its memory hardly grows with its chamber. A read that fails (storage
unreachable) does not end the stream: it retries with backoff while the client
keeps its values. Each server caps its open streams
(`HandlerConfig.MaxStreams`, 503 beyond it), gives each event 30 seconds to be
written (a client that stops reading loses its stream), and ends each stream
after 20 to 25 minutes so clients reconnect and are re-authenticated. At
shutdown, once the server stops accepting connections, each stream ends at a
random moment within 15 seconds (`HandlerConfig.StreamDrain`), so clients
reconnect to other replicas a few at a time; requests in flight finish, and
then the connections still open, whose clients stopped reading (a stream
blocked in a write, say), are closed (`shutdown`, `cmd/server.go`).
The requests' base context (`http.Server.BaseContext`) is cancelled only
once `Shutdown` returns. The port takes HTTP/2 without TLS as well
(`serverProtocols`, `cmd/server.go`), so that a proxy that terminates TLS can
share a connection between streams. The Go SDK (`pkg/refresh.go`), and the TypeScript SDK alike (`src/transport.ts`, with the same constants), reopens a stream that receives nothing (not even
a heartbeat) for 75 seconds, or no headers within the request timeout (15
seconds, unless set), and retries with jittered backoff, honoring
`Retry-After` (up to 5 minutes) and waiting minutes after 401, 403, or 404. While the stream is
down (three attempts in a row, or a minute, without a delivery, a stream open
all the while included), it also polls, so a server at its stream cap or a
proxy that buffers streams cannot freeze its flags: at once and then with
backoff while it has no chamber, and then at the polling interval, holding off
as a `Retry-After` or a refusal asks (`sdk/conformance/refresh.json` holds both
SDKs to these timings). It falls back to polling only when the server
answers a watch with a chamber (a server that predates streaming), and tries
the stream again every 5 minutes. It applies only `chamber` events, and
rejects a payload that is not a chamber (null, or `rules` absent or null),
keeping the last snapshot.

**Revisions.** Chamber reads and evaluations carry `X-Realm-Revision`
(`api.RevisionHeader`), and each stream event carries it as its `id`, when the
storage tracks revisions (`StorageEntry.Version`; transactional backends do,
`cacheable` does not). For the inherited view `Chambers.View` reports
`Lineage.Revision`: the highest `Version` among the chamber and the ancestors
it merges, so any layer's write changes it. Deleting an ancestor takes its
revision away, so the view's revision can go down: it names a version rather
than ordering versions. Streams send only changed payloads, so an event's id is
the first revision that produced it. The Go SDK keeps the revision on its
`ChamberEntry` (`Realm.Revision(ctx)` reads the pinned snapshot's); the
TypeScript clients expose `revision()`. A stream does not continue from an
`id`, and the server does not read `Last-Event-ID`: subtree streams have
positions for that (see Resuming, below).

Where the broker hears about writes depends on the backend. A `Watchable`
backend (`postgres`, `etcd`) reports every committed change, including other replicas'
writes, and that feed alone drives the broker, so every replica pushes every
change. With other backends the handler notifies the broker after its own
writes, which only reaches watchers on the same replica; run one replica with
those backends.

**Subtree watches.** `GET /v1/chambers/<root>?subtree=true&watch=true`
(`subtrees.stream` in `http/subtree.go`) sends a `chamber` event for each
view a subtree read returns, then `synced`; after that, a `chamber` event
for each view a change alters and `deleted` for each chamber deleted (see
[design/subtree.md](design/subtree.md)). The stream subscribes with
`broker.SubscribeTree` before listing the subtree, so no change falls between
the listing and the subscription. A tree subscription is woken by changes at,
above, or below its root, and records the changed paths in a dirty set,
which the stream takes after each signal: a change at or above the root may
alter every view, and a change below it alters the views at and below that
path (or creates or deletes one). Signals still coalesce, so a burst of writes
costs one pass. Past `maxDirtyPaths` (1,024) paths between two takes, the
subscription overflows and the stream **resyncs**: it lists the subtree
again, sends every view, then `deleted` for each path its client holds that
the new listing lacks, then `synced`. When the change feed may have missed
changes, no dirty path names the chambers created meanwhile, so each stream
lists its subtree again and sends what differs (`relist`); the streams of a
root share the listing. A recursive delete is announced whole, with each
deleted path, by the handler or by a feed that reports whole revisions.
`broker.Announce` records every path before it signals, so a stream that
wakes to the delete takes it whole, and resyncs when it is too large.
Each stream keeps a hash of the last data it sent for
each path and sends only views that differ, so a write that leaves a view
unchanged sends nothing; the events from one change are buffered and flushed
together. A subtree that grows past `MaxSubtreeChambers` ends its stream, and
the reconnect is refused with 413. Subtree streams count toward
`MaxStreams`.

**Resuming.** On storage that keeps a history of its changes
(`storage.Resumable`: `postgres`, `etcd`), a subtree stream can continue from
where its client was (`http/resume.go`). A client is given its **position**
with a subtree read (`api.PositionHeader`), with `synced`, with a `position`
event after the events of each change, and with a heartbeat when changes
elsewhere moved it (`subtreeStream.beat`). It holds the storage revision up to
which the client's views are complete, when the client was last sent every
view, and a hash of what decides how this server builds them. The client
sends it back as `since`, and `subtreeStream.resume` then:

1. lists the subtree's keys, once subscribed. The streams that resume before
   the next change share the listing, because all the clients of a server that
   went away come back at once;
2. asks the storage what changed after the position (`ChangedSince`), so that
   the answer covers everything the listing saw;
3. waits until this server's own change feed has delivered everything up to
   the revision of that answer (`broker.Await`), and answers 503 when that
   takes over 3 seconds. So a server that is behind never takes a client back
   to older views, and the stream hears of whatever a shared listing was too
   old to hold;
4. sends the views that changed, and `synced` with `resumed`.

The views left out are held without a hash of what was sent, so the first
change that may concern one sends it. When the server cannot tell what
changed, it sends every view instead. The counter
`realm.server.streams.resumes` says what came of each such stream, by
`outcome` (`resumeOutcome`). For this the broker must know up to which
revision it has heard every change: the feed reports whole revisions
(`WatchRevisions`), and a stream takes its dirty paths and that revision
together (`treeSubscription.Take`). See
[design/subtree.md](design/subtree.md#resuming-a-stream).

**Compression.** Subtree reads and watches are gzipped when the request's
`Accept-Encoding` allows it (q-values honoured), with `Content-Encoding: gzip`;
every subtree response, except a 400, 401, or 403, carries
`Vary: Accept-Encoding`, and errors sent before the body are never compressed. Merged chambers repeat each
other, so a `/prod/` write fanning out to 500 views costs a stream about
19 KB instead of 1.2 MB, for about 1.2 ms of CPU per stream at
`flate.BestSpeed`. Every flush a subtree response makes (the read's every 64
entries, a stream's batch of events, a heartbeat) is a deflate sync flush, so
events arrive as promptly as uncompressed ones, and a stream that ends closes
its gzip body cleanly. A stream borrows a compressor from a pool for one batch
and returns it at the flush (a compressor holds about half a megabyte), so an
idle stream holds none; batches therefore do not reference earlier ones, which
costs little, as deflate looks back only 32 KB. Since every stream compresses
its own copy of each event, `disableSubtreeCompression` in the server config
(`HandlerConfig.DisableSubtreeCompression`) turns it off. Single-chamber reads
and watches, `inherit=layers`, and evaluation streams (public, and shaped by
the caller's context) are never compressed. Both SDKs' HTTP stacks ask for
gzip and decompress as they read (the Go client must not set
`Accept-Encoding` itself, or Go's transport stops decompressing), and the Go
SDK's size bounds apply to the decompressed bytes.

A write high in the tree wakes every subtree stream below it at once, and can
change thousands of views. Rather than each stream reading them, the streams
on a replica share a **per-change read cache** (`sharedViews`): for the
broker's current generation, each stored chamber is read at most once
(`Chambers.Layer`), each view is merged from those reads once
(`Chambers.ViewFrom`), and what each kind of stream sends of it is encoded
once (`builtView`), then handed to every stream that asks. A snapshot on a `Scanner` backend first fills the cache with one `Scan`
of the root (`storage.ScanLayers`), shared by the streams of that root, so
sending every view (a stream's first load, a resync) is one scan rather
than a read per chamber. So is resuming a stream that needs many of them
(`scanOver`). A stream only shares what was read after the latest
change announced before it asked, so it never receives a view read before the
change that woke it. Shared reads are detached from the stream that started
them and bounded by the request timeout; failures are not shared (the next
caller reads again), and the cache is dropped 30 seconds after the
first read since the latest change (`sharedViewsTTL`). The Go SDK's subtree stream (`pkg/subtree.go`)
decides what each event does in `subtreeSync`, which holds no lock and does
no I/O, and applies it to the views flag reads use (`viewSet`,
`pkg/snapshot.go`, which owns their lock, version, and position). It
stages what a stream sends until the first `synced`, and then applies it all
at once. A `synced` that ends a snapshot drops the paths the stream did not
send, which is how the SDK learns of deletions made while it was
disconnected; one that says the stream resumed drops none. A view sent with
an `error`, or with rules that cannot be read (see the data model), keeps
the last good view of its path. The SDK sends its position with every stream
it opens, the first included, since its first read brought one. When it
cannot account for every view, it drops the position, and so is sent
everything. The TypeScript SDK does the same (`Subtree`,
`sdk/typescript/src/subtree.ts`), and `sdk/conformance/stream.json` holds both
to it.

## Storage

`pkg/storage/storage.go` defines `Storage{Get,Put,Delete,List,Close}` over
`StorageEntry{Key, Value, Version}`. Backends self-register in the `StorageOptions` map:

| Backend | File | Notes |
|---|---|---|
| `file` | `file.go` | JSON files on disk |
| `boltdb` | `boltdb.go` | embedded bbolt key/value store; `Transactional` (one process) |
| `bigcache` | `bigcache.go` | in-memory (dev / cache tier) |
| `gcs` | `gcs.go` | Google Cloud Storage (`bucket`, `prefix`, `endpoint`); same object layout as `s3` (`bucket.go`) |
| `s3` | `s3.go` | Amazon S3 or S3-compatible (`bucket`, `region`, `prefix`, `endpoint`, `force_path_style`) |
| `postgres` | `postgres.go` | PostgreSQL (`url`, `max_conns`); `Transactional` and `Resumable`, safe for many replicas |
| `etcd` | `etcd.go` | etcd v3 (`endpoints`, `prefix`, auth and TLS options); `Transactional` and `Resumable`, safe for many replicas |

### Capabilities and multi-replica safety

Backends can implement optional interfaces (`pkg/storage/txn.go`,
`scan.go`, `storage.go`):

- **`Transactional`** — `Txn(checks, ops)` applies several puts and deletes
  atomically if each checked key is still at the version read. Every write gets
  the next value of one storage-wide revision, which is each entry's `Version`.
  On a backend without it (`file`, `bigcache`, `gcs`, `s3`), `Update` applies
  its changes one at a time. Once it has begun, a client that disconnects or a
  request that times out does not stop it: it has `UpdateGrace` (5 seconds)
  more to finish. A crash, storage that fails partway, or a recursive delete
  too large for that time leaves the changes before that point applied.
- **`Watchable`** — `Watch(ctx)` reports every committed change (revision and
  key) in order, from any server sharing the storage.
- **`Resumable`** — a `Watchable` that keeps a history of its changes.
  `WatchRevisions(ctx)` reports them a whole revision at a time, and says when
  it may have missed some, so a server knows up to which revision it has heard
  everything. `ChangedSince(ctx, rev, root, limit)` returns the keys changed
  after a revision that concern the subtree at `root`, or says that there are
  too many or that it cannot tell, and `Head(ctx)` the current revision. The
  server follows `WatchRevisions` when it can, and `Watch` otherwise.
- **`UpdateReader`** — `ReadForUpdate(ctx, key)` reads an entry as stored,
  bypassing any copy; `Update` reads through it, so a read-modify-write never
  starts from a stale cached copy (`cacheable` reads its source).
- **`KeyValidator`** — `ValidateKey(key)` refuses keys the backend cannot
  store (`file`: names too long for the file system, and characters some file
  systems would map onto other names). `Update` checks every op's key before
  applying any; the error wraps `ErrInvalidPath`, which the server answers
  with 400.
- **`Scanner`** — `Scan(ctx, prefix)` and `ScanKeys(ctx, prefix)` yield every
  entry (or key) at or below a path in byte order of key, without a listing
  per level, a page at a time where the backend allows, and holding nothing
  another read or write waits for while the caller has an entry (`postgres`:
  pages by key, each bounded in entries and bytes, skipping `/_realm/` at
  `/`; `etcd`: pages at one revision; `boltdb`: one read transaction, copied out so a slow reader
  cannot stall writers; `gcs`, `s3`: one listing of the prefix, then a `Get`
  of each entry, several at a time (`getInOrder`); `bigcache`: one pass over the
  cache). `file` lists a level at a time: a directory walk would read as
  many directories. Subtree reads use it (see Request flow). `cacheable` over
  a `Scanner` is one, but never passes the source's `Scan` on: it lists with
  the source's `ScanKeys` and reads each key through the cache, so reads
  through a cache keep going through the cache.
- **`HealthReporter`** — `Health()` reports trouble beyond failing reads
  (`postgres`, `etcd`: a change feed that has not caught up for 30 seconds), which
  fails `/readyz`.

All read-modify-write sequences go through `storage.Update` (or
`UpdateJSON`): a chamber write with its If-Match check and history entry, the
catalog, the access log (API keys and stored grants), and the webhooks' notes
and lease. `Update` holds a
process-wide lock on the keys, so writers in one process take turns rather
than conflict. On a `Transactional` backend it also version-checks the keys it
read and retries with jittered backoff on conflict with another process, so
replicas need no shared lock.
On other backends the process-wide lock is all there is, which is why those
backends are single-replica. A backend can also implement
**`Locker`** to extend that lock to other processes: `file` takes an exclusive
lock file (`.realm-lock`, `flock` or `LockFileEx`) for the update, so processes
sharing the directory cannot lose each other's writes. `file`
also writes each entry to a temporary file and renames it into place, so
readers never see a partial entry. `boltdb` gives up after 1 second when
another process holds the database's lock.

`boltdb` is `Transactional` although only one process can open it: each
write commits in one bbolt transaction, so an `Update`'s ops (a chamber and
its history entry) land together or not at all, and every entry has a
`Version`. Values stay in the `chambers` bucket as before; revisions live
under the same keys in `versions`, and the counter in `meta`. Opening a
database gives every entry that has no revision (one written before
versions existed) a new one. `cacheable` over a `Transactional` source
(`boltdb`) is `Transactional` too: its `Txn` applies to the source and then
drops the written keys from the cache. Its reads carry no `Version`, since
the cache may answer (and a `boltdb` cache would report its own revisions);
`ReadForUpdate` reads the source, with versions, which is what `Update`
checks.

The `postgres` backend keeps every entry in one table (`realm_entries`: key,
value as bytes, revision), so its keys are the same as every other backend's.
A one-row counter (`realm_revision`) issues revisions; taking it locks it
until commit, so revisions commit in order. Each write also records its keys
in `realm_changes` and sends `NOTIFY realm_changes`. A watcher holds a `LISTEN`
connection, reads `realm_changes` past the last revision it saw whenever it is
notified, every 5 seconds, and after reconnecting, and reports that it may
have missed changes when the records it needed were already pruned (10,000
revisions are kept), when more than 1,000 changes are waiting, or when the
revision went backwards (a restore or failover). `ChangedSince` reads the same records: revisions are contiguous, so
when the first one after the position has none, they were pruned. Every
feed query runs under a 10-second timeout, after which the watcher
reconnects, and its connections use TCP keepalive. Sessions default to short
statement, lock, and idle-in-transaction timeouts, and transactions run at
READ COMMITTED; serialization failures and deadlocks are retried as
conflicts.

The `etcd` backend stores each entry at `<prefix><key>` (keys begin and end
with `/`) and uses etcd's own revisions: an entry's `Version` is its
`mod_revision`, so revisions increase but skip numbers taken by other keys in
the cluster. `Txn` compares each checked key's `mod_revision` (a missing key
compares as 0) and applies the ops, at most one per key (a later op wins), in
key order; a change over etcd's `--max-txn-ops` or `--max-request-bytes`
comes back as an error naming the limit and wrapping `storage.ErrTooLarge`,
which the server answers with 413. So does a change on `postgres` that needs
more locks, one per key, than the database has room for (`lockError`). `List` reads keys only, a page at a time, skipping the
rest of a child's keys once it has seen the child. A watcher holds an etcd
watch on the prefix from the revision after the last it reported, with
`WithRequireLeader` (a member that loses its leader ends the watch rather
than going silent), and restarts it with backoff when it ends; it reports that
it may have missed changes when the revisions it needed were compacted or the
cluster went back to an earlier revision. Every 5 seconds it reads the
cluster's revision: the feed is current when nothing was committed past what
etcd confirmed delivering (an event, or a progress notification, which it
requests when the revision has moved, and at once when a stream that resumes
waits for it). Health fails after 30 seconds without being current.
`ChangedSince` replays etcd's history after the revision: a listing cannot show
a key that was created and then deleted. Each replay is a watch on a stream of
its own, which costs a login when etcd has authentication, so one runs at a
time, and the calls that arrive meanwhile share the next (`etcdReplays`). Calls
about more than 1,000 revisions, which can take etcd too long, share replays of
their own. Before 3.5.18, a watch can lose a deletion, or never say that it has
sent every change, so `NewEtcdStorage` refuses an older etcd.

Two wrappers compose backends:

- **`cacheable`** (`cacheable.go`) — a `cache` over a `source` (e.g.
  `bigcache` over `boltdb`). Reads fill the cache; writes go to the source and
  then drop the entry from the cache, even when the write failed (it may have
  landed). A generation counter keeps a fill that read the source before a
  write from landing after it, and `Update` reads the source (`UpdateReader`).
  It refuses a source with a change feed (`Watchable`, so `postgres` and
  `etcd`), in `NewCacheableStorage` itself: another replica's write would
  leave this replica's cache stale, and the feed would go unseen.
- **Inheritance** (`storage.Chambers` in `chambers.go`, enabled by
  `inheritable: true`) is not a wrapper: the server reads chambers through
  `Chambers`, which holds the backend (`Store`, where writes, history, the
  catalog, and keys go) and whether chambers inherit. Its `View` merges a
  chamber with every ancestor along the path, up to and
  including the root chamber `/`, so child chambers inherit parent definitions and
  flags set at `/` reach every chamber; the nearest definition of a flag
  wins, whole, unless an ancestor seals it (`"sealed": true`): then the
  farthest ancestor that seals it wins, and nearer definitions are hidden.
  A missing ancestor (including `/`) contributes nothing. `View` is built
  from `Lineage` (the chamber plus each consulted ancestor, nearest first,
  in `lineage.go`) and `Lineage.Merge`, so the layers view and the merged
  view cannot disagree, and so are the views subtree reads and streams build
  (`ReadTree`, `ViewFrom`). It still reads every layer on each `View`, but
  parses and encodes only what changed (`chambers_cache.go`): it keeps each
  chamber
  as last parsed, reused only for the same stored bytes, and each merged view
  as last encoded, reused only while it was merged from those same parsed
  chambers; every read of a chamber's layer (`Layer`, which streams and
  writes use too) shares the parses. Nothing needs invalidating, so writes
  through other replicas are seen at once; both caches are capped at 8 MiB
  and forget entries at random.

Recommended production setups: `postgres` (or `etcd`) for several replicas, or
`cacheable` (`bigcache` over `s3`) as a single replica. SDKs evaluate in
memory, so storage latency only affects writes, cold start, and the
evaluation endpoint.

Server config (`configs/realm.json`, parsed in `cmd/config.go`) selects the
storage type and options (`storage.Open` refuses an option the type does not
have), TLS cert/key, port, and `inheritable`. `realm server`, `realm client`,
and `realm health` find the file the same way (`findConfig`): `--config`, then `$REALM_CONFIG`,
then `realm/realm.json` in the user config directory, then
`/etc/realm/realm.json` — never the working directory.

## Observability

OpenTelemetry is set up in `trace/otel.go` (traces + metrics, OTLP/stdout
exporters). It is off unless `--traces` / `$REALM_TRACES` selects `otlp` or
`stdout` (`cmd/root.go`); the exporter is configured by the standard `OTEL_*`
environment variables, which override the default `service.name` of `realm`. The server wraps its whole
handler chain in one `otelhttp` span per request (named by route, so refused
requests are traced too, and without the query of a sign-in callback, which
holds the provider's authorization code); probes and watch streams are not
traced. Logging goes through `helper/logging` — a zerolog `TracedLogger` accessed as
`logging.Ctx(ctx)` that writes JSON lines to standard error, so logs are
correlated with the active span. Handlers and commands wrap work in
`tracer.Start(ctx, "…")`; storage spans mark failures with an error status
(`recordError`). The SDK never installs providers or touches zerolog globals;
`WithLogger` routes its logs. It counts each value a getter serves in
`realm.flag.evaluations` (by flag and serving rule), as the evaluation
endpoint and the TypeScript `ServerClient`'s `meter` option do: process-wide
atomic counters in `internal/evaluations`, observed when the provider
collects, which each view finds on a flag's first read (`pkg/evaluations.go`),
so later reads never allocate. Each value served is also set on the span of
the getter's context, when it records (`realm.rule.<flag>`, and
`realm.flag.<flag>` for boolean and number flags), as the `ServerClient`'s
`trace` option does: each view builds a flag's attributes on the first read
a span records, so later reads hand the span attributes it holds
([docs/design/monitoring.md](design/monitoring.md)). By default the SDK logs at `info` and above, with a
`component=realm` field, and rate-limits failures: the first, the recovery,
and repeats at most every 5 minutes.

`GET /healthz` is liveness; `GET /readyz` is readiness (storage answers, its
change feed is current on `postgres` and `etcd`, not draining). `realm health` (`cmd/health.go`), the container image's
`HEALTHCHECK`, asks the server on its own machine for `/healthz`.

The outermost handler, `withLifecycle` (`http/lifecycle.go`), runs around
everything else, tracing included. It sets per-request deadlines: a request's
body must arrive within the request timeout, and the response be taken within
`responseWriteGrace` more. `http.Server.ReadTimeout` and `WriteTimeout` stay unset, because
they would also cut off watch streams; streams lift the read deadline once
their request is read and bound each write instead. It also gives each request
an ID (`X-Request-Id`, reused from a proxy when safe) and a logger carrying it,
recovers panics into a 500 (or an aborted response, once one has begun), and
writes one access log line per request, whose level reflects what happened
(`logAccess`). Handlers report the caller and, through `respondErr`
(`noteFailure`), why a request failed to it through `requestInfo`; only
server errors (5xx) get a log line of their own.
`http.Server.ErrorLog` routes net/http's own messages into the same log.

## Path to LaunchDarkly parity

| Capability | Status | Where |
|---|---|---|
| Typed flags (bool/number/string/custom) | ✅ Done | `pkg/rule.go` |
| Version targeting (semver ranges, build SHAs) | ✅ Done | `pkg/targeting.go` |
| **Percentage rollout (deterministic, `bucketBy` any attribute)** | ✅ Done | `pkg/targeting.go` |
| Hierarchy / inheritance | ✅ Done | `pkg/storage/chambers.go`, `pkg/storage/lineage.go` |
| Attribute targeting (ordered rules on `EvaluationContext.Attributes`) | ✅ Done | `pkg/targeting.go`, `pkg/flag.go` |
| Scheduled rules (one-off time windows) | ✅ Done | `Schedule` in `pkg/targeting.go`; evaluation streams re-send at bounds |
| Per-flag targeting off (serve the default, keep the rules) | ✅ Done | `PausedTargeting` in `pkg/flag.go`; Pause/Resume in `http/realm-ui` |
| Flag descriptions, owners, lifecycles, and value constraints (bind the chambers below) | ✅ Done | `pkg/schema.go`, `pkg/flag.go`, `http/constraints.go`, `http/realm-ui` ([design](design/constraints.md)) |
| Recurring schedules (weekly windows in a time zone) | ⬜ Next | `pkg/targeting.go` |
| Optimistic concurrency, change history, attribute catalog | ✅ Done | `http/write.go`, `http/meta.go`, `http/meta_handlers.go` |
| S3 storage | ✅ Done | `pkg/storage/s3.go` |
| Postgres storage + multi-replica safety | ✅ Done | `pkg/storage/postgres.go`, `storage.Update` in `pkg/storage/txn.go` |
| etcd storage (multi-replica) | ✅ Done | `pkg/storage/etcd.go`; shared contract tests in `pkg/storage/conformance_test.go` |
| **Real-time streaming ("immediately sourced", SSE)** | ✅ Done | `http/broker.go`, `streamChamber` in `http/stream.go`, `Realm.stream` in `pkg/refresh.go` |
| Webhooks that tell a website to refresh after writes | ✅ Done | `webhooks/`, `http/write.go`, `server.webhooks` ([design](design/webhooks.md)) |
| SDKs that tell an application when a schedule next changes its values | ✅ Done | `Realm.ValidUntil`, `pin().validUntil()` in `sdk/typescript` ([design](design/webhooks.md#schedules)) |
| Cross-replica stream fanout (multi-instance) | ✅ Done | `Watchable` storage feeds the broker (`http/handler.go`) |
| Subtree reads/watches; a chamber per request from a path template | ✅ Done | `http/subtree.go`, `pkg/storage/subtree.go`, `WithPathTemplate`, `pathTemplate` in `sdk/typescript` ([design](design/subtree.md)) |
| Revisions on reads, stream event ids, and in the SDKs | ✅ Done | `Lineage.Revision`, `api.RevisionHeader`, `Realm.Revision`, `revision()` in `sdk/typescript` |
| Subtree streams that resume after a reconnect, on any replica (Postgres, etcd) | ✅ Done | `http/resume.go`, `storage.Resumable`, `client.HttpClient.WatchSubtreeSince`, `pkg/subtree.go`, `sdk/typescript/src/subtree.ts` ([design](design/subtree.md#resuming-a-stream)) |
| SDK API keys + OIDC/GitHub sign-in for the UI, roles | ✅ Done | `auth/`, `http/auth.go` |
| Per-path roles for signed-in users | ✅ Done | `Grant.Paths`, `Config.RolesFor`, `Principal.RoleAt` in `auth/`; `http/realm-ui/src/utils/access.ts` |
| Group grants from the identity provider (OIDC `groupsClaim`, GitHub teams) | ✅ Done | `Grant.Groups`, `ProviderConfig.GroupsClaim`, `groupsTTL` in `auth/` ([design](design/auth.md#groups)) |
| A signed access log of every key, grant, and config change (`/v1/access`) | ✅ Done | `auth/accesslog.go`, `auth/signing.go`, `handleAccess` in `http/auth.go` ([design](design/auth.md#the-access-log)) |
| The Access page: the access log, its repair, and a banner for admins | ✅ Done | `http/realm-ui/src/components/AccessPage.tsx`, `accessLogProblem` in `/v1/auth/me` |
| Stored grants (`/v1/grants`), which add to the config's | ✅ Done | `auth/grants.go`, `handleGrants` in `http/auth.go` ([design](design/auth.md#stored-grants)) |
| The Access page's grants: stored ones added and removed, the config's listed | ✅ Done | `http/realm-ui/src/components/GrantsSection.tsx` ([design](design/auth.md#stored-grants)) |
| One injected secret per install, admin key hashes, credential formats, `realm generate` | ✅ Done | `auth/secrets.go`, `utils.ResolveRef`, `cmd/generate.go` ([design](design/auth.md#secrets)) |
| TypeScript SDK + server-side evaluation endpoint | ✅ Done | `sdk/typescript`, `http/evaluate.go`, shared cases in `sdk/conformance` |
| Audit log of flag changes | ✅ Done | per-chamber history with the authenticated actor (`http/meta.go`) |
| Multi-language SDKs | ⬜ Next | one language at a time ([goals](GOALS.md#what-comes-first)) |
| UI editing of targeting, rollouts, diff confirmation, history/restore | ✅ Done | `http/realm-ui` |
