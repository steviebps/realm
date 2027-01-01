# pkg

What a change in `pkg/` needs beyond the root `CLAUDE.md`. Paths here are
relative to `pkg/` unless they start at the repository's root.

## What is here

Core domain + SDK (package `realm`). The files "Domain vocabulary" names hold
the model; these hold the SDK:

- `snapshot.go`: the snapshot flag reads evaluate against (`chamberSnapshot`
  for `WithPath`, `subtreeSnapshot` for `WithPathTemplate`: the only place the
  two modes differ; both hold their views in a `viewSet`, which owns their
  lock and version: change them only through its `edit` / `editIf`, and in
  those through `apply` / `replace`, which note whether the flags changed)
- `listeners.go`: the functions `Subscribe` calls, which `viewSet` notifies
- `refresh.go`: refresh
- `evaluations.go`: `realm.flag.evaluations` and the span attributes of
  getters (each `ChamberEntry` a Realm builds finds a flag's counters on its
  first read, and its span attributes on the first a span records, so later
  reads never allocate)
- `template.go`: path templates (parse, resolve)
- `evaluator.go`: `Evaluator`, which the server's evaluation streams share to
  evaluate a chamber for many contexts (it serves what `Chamber.Evaluate`
  does, held to it by `TestConformance`)
- `subtree.go`: subtree reads and streams (what each stream event does to the
  views held is `subtreeSync`, which holds no lock and does no I/O)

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
  `NewContextWithEvaluation`, whose pins only the Realm that made them reads;
  `Ready` / `Subscribe`; `Revision` / `ChamberPath`; `ValidUntil`, when
  a schedule of the chamber next starts or ends, for an application that
  caches what it builds). With
  `WithPathTemplate` it holds a view per path of the subtree at the
  template's root (`pkg/subtree.go`) and their position, from which each
  stream it opens resumes, and `NewContextWithEvaluation` pins the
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

`http/CLAUDE.md` has the server's metadata, and `auth/CLAUDE.md` the
principal.

## Conventions

- **SDK config uses functional options** (`WithX(...) RealmOption`). Extend that
  pattern rather than adding constructor parameters.
- **JSON runs on Go's v2 engine.** Code uses the `encoding/json` API, which
  Go 1.27 implements on `encoding/json/v2`; `pkg` also streams with
  `encoding/json/jsontext` (`checkFields`), so `GOEXPERIMENT=nojsonv2` is not
  supported. Decode each value once: every `json.Unmarshal` a custom
  `UnmarshalJSON` makes of its input rescans it (`Flag.UnmarshalJSON` reads
  a flag in one pass; `BenchmarkChamberUnmarshal`, `BenchmarkParseChamber`).
- **Domain types validate in `UnmarshalJSON`.** Values that depend on the
  flag's type (like `TargetingRule.Value`) are type-checked by the owning
  `Flag` via `Rule.assertType`; other types validate their own invariants.
  Give them json tags so they round-trip through the server, which stores a
  write as `realm.ParseChamber` returned it, marshaled again
  (`http/write.go`).

## Testing

- Add `RunParallel` benchmarks for hot evaluation paths (see `pkg/rule_test.go`,
  `pkg/targeting_test.go`); evaluation is allocation-free — keep it that way.
- A test in `pkg` that serves its Realm from a handler uses `inMemory`
  (`pkg/inmemory_test.go`): `net/http`'s own client and server over
  `httptest.NewTestServer`'s network in memory, which, unlike a socket, lets a
  bubble's clock move.
