# What OpenTelemetry and OpenFeature say about recording flag evaluations

Research for [#275](https://github.com/steviebps/realm/issues/275), part of the map
[#274](https://github.com/steviebps/realm/issues/274). Gathered on 2026-12-14
from primary sources: the specifications, their repositories, and the source of
the hooks. This branch is never merged.

Sections 1 to 3 report what the sources say. Section 4 lines realm's concepts
up against them; it is analysis for the grilling tickets, not a decision.

## The answer in brief

- **OpenTelemetry** defines one record: a **log-based event** named
  `feature_flag.evaluation`, emitted on *every* evaluation, even when the
  result repeats. It carries `feature_flag.key` (required), the result as
  `feature_flag.result.variant` or `feature_flag.result.value`,
  `feature_flag.result.reason`, `feature_flag.provider.name`,
  `feature_flag.context.id`, `feature_flag.set.id`, `feature_flag.version`,
  and, on errors, `error.type` and `feature_flag.error.message`. The event and
  every `feature_flag.*` attribute have been **Release Candidate** since
  v1.35.0 (2025-06-30); a stabilization issue is open. OpenTelemetry defines
  **no span convention** (the span event was removed in v1.29.0) and **no
  feature-flag metrics**.
- **OpenFeature** gives every evaluation a `value`, an optional `variant` (a
  name for the *value*), a `reason` (`STATIC`, `DEFAULT`, `TARGETING_MATCH`,
  `SPLIT`, `CACHED`, `DISABLED`, `UNKNOWN`, `STALE`, `ERROR`, or any other
  string), error codes, and `flag metadata`. Its Appendix D maps these onto
  the OpenTelemetry attributes. Three metadata keys are well known:
  `contextId`, `flagSetId`, and `version`.
- **OpenFeature's hooks** differ by language. Go records a **span event**
  and four counters; it records the value and the targeting key every time,
  with no option to leave them out. JavaScript has one package for server and
  web: a **log event** hook (the one it recommends), a span-event hook, a
  span-per-evaluation hook, and the same four counters, and it can leave out
  any attribute.
- **Neither standard has a slot for the rule that served a value, or for the
  contexts a rollout left out.** OpenFeature's `variant` names a value, and
  several rules can serve one variant. The cohort-like names the standards
  use ("control", "treatment") are variants.

## Versions read

| Source | Version | Date |
|---|---|---|
| OpenTelemetry semantic conventions | [v1.46.0](https://github.com/open-telemetry/semantic-conventions/releases/tag/v1.46.0) (`main` differs only in link format) | 2026-12-14 |
| OpenTelemetry specification | [v1.63.0](https://github.com/open-telemetry/opentelemetry-specification/releases/tag/v1.63.0) | 2026-11-23 |
| OpenFeature specification | [v0.9.0](https://github.com/open-feature/spec/releases/tag/v0.9.0) (the sections read are unchanged on `main`) | 2026-07-29 |
| OpenFeature Go OTel hooks | [`hooks/open-telemetry/v0.3.8`](https://github.com/open-feature/go-sdk-contrib/blob/hooks/open-telemetry/v0.3.8/hooks/open-telemetry/CHANGELOG.md) | 2026-09-22 |
| OpenFeature Go SDK (`telemetry` package) | [v1.20.1](https://github.com/open-feature/go-sdk/releases/tag/v1.20.1) | 2026-12-05 |
| `@openfeature/open-telemetry-hooks` (JS server and web) | [1.0.0](https://github.com/open-feature/js-sdk-contrib/blob/open-telemetry-hooks-v1.0.0/libs/hooks/open-telemetry/CHANGELOG.md), the latest on npm | 2025-10-09 |
| `@openfeature/core` (`createEvaluationEvent`) | [core-v1.12.0](https://github.com/open-feature/js-sdk/releases/tag/core-v1.12.0) | 2026-07-28 |
| OFREP (OpenFeature Remote Evaluation Protocol) | [openapi.yaml 0.4.0](https://github.com/open-feature/protocol/blob/main/service/openapi.yaml), last changed 2026-09-30 | — |

## 1. OpenTelemetry semantic conventions

### 1.1 The record is a log-based event

- The page says evaluations SHOULD be recorded as attributes on an
  [Event](https://opentelemetry.io/docs/specs/otel/logs/data-model/#events)
  passed to a Logger's emit operation. An Event is a log record with an event
  name. The event name MUST be `feature_flag.evaluation`.
  ([feature-flags-events.md](https://github.com/open-telemetry/semantic-conventions/blob/v1.46.0/docs/feature-flags/feature-flags-events.md),
  [events.yaml](https://github.com/open-telemetry/semantic-conventions/blob/v1.46.0/model/feature-flags/events.yaml))
- It SHOULD be emitted whenever a flag is evaluated, "even if the result is
  the same". The page's own example is a flag evaluated on every button
  click. ([events.yaml](https://github.com/open-telemetry/semantic-conventions/blob/v1.46.0/model/feature-flags/events.yaml))
- The event has no body. The value moved from the body into an attribute in
  v1.34.0 (2025-05-19).
  ([CHANGELOG](https://github.com/open-telemetry/semantic-conventions/blob/v1.46.0/CHANGELOG.md), #1990)
- **Span events were removed.** Until v1.28.0 a separate page defined a span
  event named `feature_flag` ("SHOULD be recorded as an Event on the span
  during which it occurred"), with `feature_flag.key`,
  `feature_flag.provider_name`, and `feature_flag.variant`.
  ([v1.28.0 spans page](https://github.com/open-telemetry/semantic-conventions/blob/v1.28.0/docs/feature-flags/feature-flags-spans.md))
  v1.29.0 (2024-11-28) removed it "in favor of log-based event".
  ([CHANGELOG v1.29.0](https://github.com/open-telemetry/semantic-conventions/blob/v1.46.0/CHANGELOG.md), #1440)
- **Attributes on the active span are not defined** anywhere in the
  conventions. In v1.46.0, `feature_flag.*` attributes appear only in the
  feature-flag registry and event (a code search of `model/` finds no other
  use).
- A log record emitted inside a span is joinable to it. The SDK MUST fill the
  record's trace context fields (TraceId, SpanId) from the current or passed
  Context.
  ([logs SDK spec](https://github.com/open-telemetry/opentelemetry-specification/blob/v1.63.0/specification/logs/sdk.md))

### 1.2 Attributes of `feature_flag.evaluation`

From [feature-flags-events.md](https://github.com/open-telemetry/semantic-conventions/blob/v1.46.0/docs/feature-flags/feature-flags-events.md)
and [registry.yaml](https://github.com/open-telemetry/semantic-conventions/blob/v1.46.0/model/feature-flags/registry.yaml):

| Attribute | Type | Requirement | Stability | Meaning |
|---|---|---|---|---|
| `feature_flag.key` | string | Required | RC | The flag's lookup key |
| `feature_flag.result.variant` | string | Conditionally required: if the provider supplies a variant or equivalent | RC | "A semantic identifier for an evaluated flag value", e.g. `red` for `#c05543`; examples `red`, `true`, `on` |
| `feature_flag.result.value` | **any** | Conditionally required: **only if the provider has no variant**; otherwise "should be treated as opt-in" | RC | The evaluated value. Values may be large or sensitive, so redacting or limiting them is the instrumentation's job. |
| `feature_flag.result.reason` | enum (open) | Recommended | RC | How the value was determined (§1.3) |
| `feature_flag.provider.name` | string | Recommended | RC | Identifies the flag provider |
| `feature_flag.context.id` | string | Recommended | RC | "The unique identifier for the flag evaluation context. For example, the targeting key." |
| `feature_flag.set.id` | string | Recommended | RC | The id of the [flag set](https://openfeature.dev/specification/glossary/#flag-set) the flag belongs to; examples `proj-1`, `ab98sgs`, `service1/dev` |
| `feature_flag.version` | string | Recommended | RC | "The version of the ruleset used during the evaluation", any stable value that uniquely identifies the ruleset; examples `1`, `01ABCDEF` |
| `error.type` | string | Conditionally required: iff an error occurred | **Stable** (the attribute) | Error class (§1.3) |
| `feature_flag.error.message` | string | Recommended iff an error occurred and `error.type` does not say enough | RC | Human-readable detail. It should add context, not repeat `error.type`. |

Context id, set id, and version are only *recommended*. A record without the
context id conforms.

### 1.3 Reason values and error types

- **`feature_flag.result.reason`**, well-known values (lower snake case; a
  value that applies MUST be used, and a custom value MAY be used otherwise):
  `static`, `default`, `targeting_match`, `split` ("pseudorandom
  assignment"), `cached`, `disabled` ("the flag being disabled in the
  management system"), `unknown`, `stale`, `error`.
  ([registry.yaml](https://github.com/open-telemetry/semantic-conventions/blob/v1.46.0/model/feature-flags/registry.yaml))
- **`error.type`**, well-known values: `flag_not_found`, `invalid_context`,
  `parse_error`, `provider_fatal`, `provider_not_ready`,
  `targeting_key_missing`, `type_mismatch`, `general`.
  ([events.yaml](https://github.com/open-telemetry/semantic-conventions/blob/v1.46.0/model/feature-flags/events.yaml))
- Both lists are OpenFeature's reasons and error codes, lower-cased (§2.2).

### 1.4 Stability, renames, and deprecations

- **Status:** the page header says *Development*. The event and every
  `feature_flag.*` attribute are *Release Candidate*, set by
  [#2277](https://github.com/open-telemetry/semantic-conventions/pull/2277)
  (merged 2025-05-22, released in v1.35.0 on 2025-06-30). Release Candidate
  means feature-complete and ready to be declared stable. Breaking changes
  are "only allowed under special circumstances", with prior notice where
  possible.
  ([maturity levels](https://github.com/open-telemetry/opentelemetry-specification/blob/v1.63.0/specification/maturity-levels.md))
- **Renames** (old names are kept as deprecated in
  [registry-deprecated.yaml](https://github.com/open-telemetry/semantic-conventions/blob/v1.46.0/model/feature-flags/deprecated/registry-deprecated.yaml)):

  | Old | New | Release |
  |---|---|---|
  | `feature_flag.system` | `feature_flag.provider_name` (renamed back) | v1.29.0, 2024-11-28 |
  | span event `feature_flag` | log event `feature_flag.evaluation` | v1.29.0, 2024-11-28 |
  | `feature_flag.variant` | `feature_flag.result.variant` | v1.32.0, 2025-03-31 |
  | `feature_flag.evaluation.reason` | `feature_flag.result.reason` | v1.32.0, 2025-03-31 |
  | `feature_flag.evaluation.error.message` | `error.message` | v1.33.0, 2025-05-02 |
  | `feature_flag.provider_name` | `feature_flag.provider.name` | v1.33.0, 2025-05-02 |
  | event body `value` | `feature_flag.result.value` | v1.34.0, 2025-05-19 |
  | `error.message` | `feature_flag.error.message` | v1.40.0, 2026-02-19 |

  The last row: `error.message` is deprecated in every convention, in favor
  of domain-specific attributes.
  ([#3308](https://github.com/open-telemetry/semantic-conventions/pull/3308),
  [error deprecated registry](https://github.com/open-telemetry/semantic-conventions/blob/v1.46.0/model/error/deprecated/registry-deprecated.yaml))
- **Open issues that could still change it:**
  - [#3409](https://github.com/open-telemetry/semantic-conventions/issues/3409)
    (2026-02-08), *Stabilize feature-flag semantic conventions*. The only
    blocker it named was `error.message`, since resolved by #3308; the
    feature-flag approvers aim for 2026.
  - [#3452](https://github.com/open-telemetry/semantic-conventions/issues/3452)
    (2026-02-18) proposes replacing `error.type` with
    `feature_flag.error.type`. Maintainers pushed back: `error.type` is the
    cross-signal error attribute.
  - [#4035](https://github.com/open-telemetry/semantic-conventions/issues/4035)
    (2026-08-24) asks the page to say that `feature_flag.evaluation` is not
    experiment exposure. A flag can be evaluated speculatively, repeatedly, or
    on a path that never shows the treatment.
  - [#1149](https://github.com/open-telemetry/semantic-conventions/issues/1149)
    (2024) is a stale tracking issue for flag "impressions".
  - [#4401](https://github.com/open-telemetry/semantic-conventions/issues/4401)
    (2026-11-27) migrates the event to the v2 model syntax, with no change in
    meaning.

### 1.5 No metrics

The feature-flag model holds only `registry.yaml`, `events.yaml`, and
`deprecated/`: there is no metric convention.
([model/feature-flags](https://github.com/open-telemetry/semantic-conventions/tree/v1.46.0/model/feature-flags))
The `feature_flag.evaluation_*` counters in §3.4 are OpenFeature's, not
OpenTelemetry's.

### 1.6 Where OpenTelemetry is going: span events → log events

- [OTEP 4430](https://github.com/open-telemetry/opentelemetry-specification/blob/v1.63.0/oteps/4430-span-event-api-deprecation-plan.md)
  (merged 2025-04-25) plans to deprecate the Span `AddEvent` and
  `RecordException` APIs in favor of emitting events through the Logs API.
  - An SDK log processor will be able to turn log-based events back into span
    events, for backends that need them in the span's envelope.
  - Details that need no timestamp should become attributes on the span.
- As of spec v1.63.0, `AddEvent` is not yet marked deprecated.
  ([trace API](https://github.com/open-telemetry/opentelemetry-specification/blob/v1.63.0/specification/trace/api.md#add-events))
- The Logs API is Stable "except where otherwise specified". Its emit
  operation takes an optional Event Name. It also offers `Enabled`, which lets
  instrumentation skip building a record that would be dropped.
  ([logs API](https://github.com/open-telemetry/opentelemetry-specification/blob/v1.63.0/specification/logs/api.md),
  [data model `EventName`](https://github.com/open-telemetry/opentelemetry-specification/blob/v1.63.0/specification/logs/data-model.md#field-eventname))
- **Language support:**
  - Both Go and JS support setting EventName.
    ([compliance matrix](https://github.com/open-telemetry/opentelemetry-specification/blob/v1.63.0/spec-compliance-matrix.md))
  - Go's Logs API and SDK became stable in v1.47.0 (2026-10-02).
    ([Go CHANGELOG](https://github.com/open-telemetry/opentelemetry-go/blob/v1.48.0/CHANGELOG.md))
  - JS moved the Logs API into `@opentelemetry/api` 1.10.0 (2026-10-20) and
    marked `@opentelemetry/sdk-logs` stable in 3.0.0 (2026-10-20).
    ([api CHANGELOG](https://github.com/open-telemetry/opentelemetry-js/blob/main/api/CHANGELOG.md),
    [CHANGELOG](https://github.com/open-telemetry/opentelemetry-js/blob/main/CHANGELOG.md))
  - The separate `@opentelemetry/api-logs` package is still 0.x (0.223.0).

## 2. OpenFeature specification

### 2.1 Evaluation details

Every detailed evaluation returns the following
([types.md](https://github.com/open-feature/spec/blob/v0.9.0/specification/types.md#evaluation-details)):

- flag key
- value
- error code and error message (on failure)
- reason
- variant
- flag metadata

A provider returns the same fields, minus the flag key, as *resolution
details*.
([types.md](https://github.com/open-feature/spec/blob/v0.9.0/specification/types.md#resolution-details))
The application sees them through the detailed evaluation functions, and
hooks see them in `after` and `finally`.
([hooks 4.3.6, 4.3.8](https://github.com/open-feature/spec/blob/v0.9.0/specification/sections/04-hooks.md))

### 2.2 Reasons and error codes

- **Reasons** (upper case):
  - `STATIC`
  - `DEFAULT`: fell back to a preconfigured value; there was no dynamic
    evaluation, or it gave no result.
  - `TARGETING_MATCH`: "a dynamic evaluation, such as a rule or specific
    user-targeting".
  - `SPLIT`: pseudorandom assignment.
  - `CACHED`
  - `DISABLED`: the flag is disabled in the management system.
  - `UNKNOWN`
  - `STALE`
  - `ERROR`

  A reason "should not be limited to" these; any string is allowed.
  ([types.md](https://github.com/open-feature/spec/blob/v0.9.0/specification/types.md#resolution-reason))
- **Error codes**: `PROVIDER_NOT_READY`, `FLAG_NOT_FOUND`, `PARSE_ERROR`,
  `TYPE_MISMATCH`, `TARGETING_KEY_MISSING`, `INVALID_CONTEXT`,
  `PROVIDER_FATAL`, `GENERAL`.
  ([types.md](https://github.com/open-feature/spec/blob/v0.9.0/specification/types.md#error-code))
- Integrations lower-case both lists for OpenTelemetry.
  ([Appendix D](https://github.com/open-feature/spec/blob/v0.9.0/specification/appendix-d-observability.md))

### 2.3 Variants are names of values, not of rules

- The glossary's model:
  - A flag has many variants, and each variant has one value.
  - Rules "link to" variants: a rule assigns a variant.
  - A variant lets one refer to a value without including it.

  ([glossary](https://github.com/open-feature/spec/blob/v0.9.0/specification/glossary.md#variant))
- A provider SHOULD set `variant` to "a string identifier corresponding to
  the returned flag value". It may mean something only to the flag system, as
  a UUID or an index does.
  ([providers 2.2.4](https://github.com/open-feature/spec/blob/v0.9.0/specification/sections/02-providers.md))
- Appendix D's examples of variants include "control"/"treatment". The
  standards name a cohort through its variant.
  ([Appendix D, footnote 1](https://github.com/open-feature/spec/blob/v0.9.0/specification/appendix-d-observability.md))

### 2.4 Flag metadata and the OpenTelemetry mapping (Appendix D)

- Flag metadata is a string-keyed map of boolean, string, or number values.
  Providers SHOULD fill it.
  ([providers 2.2.9–2.2.10](https://github.com/open-feature/spec/blob/v0.9.0/specification/sections/02-providers.md))
- [Appendix D](https://github.com/open-feature/spec/blob/v0.9.0/specification/appendix-d-observability.md)
  ([rendered](https://openfeature.dev/specification/appendix-d), last
  changed 2026-05-04) maps evaluation details to the event:

  | From | To |
  |---|---|
  | flag key | `feature_flag.key` |
  | variant | `feature_flag.result.variant` |
  | value | `feature_flag.result.value` (required when there is no variant, recommended otherwise) |
  | reason | `feature_flag.result.reason` |
  | error code | `error.type` |
  | error message | `error.message` |

- It maps three well-known metadata keys:

  | Metadata key | To | Meaning |
  |---|---|---|
  | `contextId` | `feature_flag.context.id` | The subject; the targeting key when the key is absent |
  | `flagSetId` | `feature_flag.set.id` | The flag set |
  | `version` | `feature_flag.version` | Format unspecified; may version the flag or the flag set |

- Provider metadata `name` maps to `feature_flag.provider.name`.
- It lists three ways to emit:

  | Pattern | Appendix D's view |
  |---|---|
  | span events | marked *recommended* |
  | event logging | "aligns with OpenTelemetry's emerging direction" |
  | standalone spans | one per evaluation |

  It adds a note that OpenTelemetry is moving from span events to log events
  (§1.6).
- Its implementation guide asks hooks to:
  - emit in `finally`
  - never throw
  - let users control whether values are recorded, with redaction and size
    limits
  - support `attributeMapper`, `excludeAttributes`, `excludeExceptions`, and
    `eventMutator`
- **Drift:** Appendix D still maps the error message to `error.message`,
  which semconv deprecated in v1.40.0 for `feature_flag.error.message` (§1.4).
  Appendix D also calls the value *recommended* when a variant is present,
  where semconv says *opt-in*.

### 2.5 What a provider has to supply for the hooks to work

| Item | Required by | What the hooks use it for |
|---|---|---|
| provider `metadata.name` | MUST ([2.1.1](https://github.com/open-feature/spec/blob/v0.9.0/specification/sections/02-providers.md)) | `feature_flag.provider.name` |
| `value` | MUST ([2.2.3](https://github.com/open-feature/spec/blob/v0.9.0/specification/sections/02-providers.md)) | `feature_flag.result.value` |
| `variant` | SHOULD (2.2.4) | `feature_flag.result.variant`; without it, the value becomes required |
| `reason` | SHOULD (2.2.5) | `feature_flag.result.reason`; hooks write `unknown` when it is missing |
| errors with an error code | MUST, on abnormal execution (2.2.7) | `error.type` and the message |
| flag metadata `contextId`, `flagSetId`, `version` | SHOULD (2.2.9); keys from Appendix D | context id, set id, version |

The SDK supplies the rest: hook context with flag key, evaluation context,
targeting key, and provider metadata.
([hooks 4.1.1–4.1.2](https://github.com/open-feature/spec/blob/v0.9.0/specification/sections/04-hooks.md))
The status badges: providers' resolution section is *stable*; hooks are
*hardening*.

### 2.6 Outcomes: the Tracking API (experimental)

- `client.track(eventName, context?, details?)`, where details carry an
  optional numeric value plus other fields. It associates "feature flag
  evaluations with subsequent actions or application states" for
  experimentation. The provider forwards it to its analytics system.
  ([06-tracking.md](https://github.com/open-feature/spec/blob/v0.9.0/specification/sections/06-tracking.md),
  status *experimental*)
- It does not go to OpenTelemetry.
- Two open spec issues from KubeCon EU 2026, both opened 2026-03-30:
  - [#370](https://github.com/open-feature/spec/issues/370): standard context
    fields, and experiment ids grouping several flags.
  - [#371](https://github.com/open-feature/spec/issues/371): an official
    evaluation-metrics hook for experimentation, with counts by reason,
    variant distribution, and unique targeting keys.

  Commenters on both repeat that evaluation is not exposure.

### 2.7 OFREP: OpenFeature's HTTP evaluation protocol

- [OFREP](https://github.com/open-feature/protocol/blob/main/service/openapi.yaml)
  (OpenAPI version 0.4.0) defines two endpoints: `POST
  /ofrep/v1/evaluate/flags/{key}`, and a bulk `POST /ofrep/v1/evaluate/flags`.
  Bulk changes arrive over polling or SSE
  ([ADR 0008](https://github.com/open-feature/protocol/blob/main/service/adrs/0008-sse-for-bulk-evaluation-changes.md)).
  Static-context (browser) providers persist values locally
  ([ADR 0009](https://github.com/open-feature/protocol/blob/main/service/adrs/0009-local-storage-for-static-context-providers.md)).
- A successful evaluation carries:
  - `key`
  - `value` (absent for "use the code default")
  - `reason`, one of `STATIC`, `TARGETING_MATCH`, `SPLIT`, `DISABLED`, or
    `UNKNOWN`; the enum has no `DEFAULT`
  - `variant`
  - `metadata`, a map of boolean, string, or number values described as
    "useful for telemetry"
- This is the same job as realm's `POST /v1/evaluate/<path>` and its stream,
  and OpenFeature ships OFREP providers in many languages
  ([Go contrib providers](https://github.com/open-feature/go-sdk-contrib/tree/main/providers/ofrep)).

## 3. OpenFeature's OpenTelemetry hooks

### 3.1 Go: `github.com/open-feature/go-sdk-contrib/hooks/open-telemetry` v0.3.8

- **The traces hook** (`NewTracesHook`) runs in `Finally`. It adds a **span
  event** named `feature_flag.evaluation` to
  `trace.SpanFromContext(ctx)`, using semconv Go package v1.37.0.
  ([traces.go](https://github.com/open-feature/go-sdk-contrib/blob/hooks/open-telemetry/v0.3.8/hooks/open-telemetry/pkg/traces.go))
- It always records `feature_flag.key`, `feature_flag.provider.name`, and
  `feature_flag.result.value`:
  - Scalar values are recorded, and so are slices of them.
  - A value that is neither (a map, say) is recorded only as a `fmt.Stringer`.
  - The value is recorded even when a variant is present.
- It sets `feature_flag.result.variant` when there is one, and
  `feature_flag.result.reason` (lower case, `unknown` for unrecognized
  reasons).
- It always sets `feature_flag.context.id`, from the `contextId` metadata or
  else the targeting key. It is set even when empty, and no option removes it.
- It sets set id and version from metadata.
- On error it adds `error.type` and the deprecated `error.message`.
- The only option adds attributes from flag metadata
  (`WithTracesAttributeSetter`).
- **There is no log-event hook in Go contrib.** The package holds only
  `traces.go` and `metrics.go`.
- **The Go SDK's own helper**: `telemetry.CreateEvaluationEvent` in
  `github.com/open-feature/go-sdk/openfeature/telemetry` returns the event
  name and an attribute map for a user's own hook to emit as a log record.
  ([telemetry.go](https://github.com/open-feature/go-sdk/blob/v1.20.1/openfeature/telemetry/telemetry.go))
  - It follows Appendix D more closely: it records the value **only when
    there is no variant**.
  - It still writes `error.message`, and the targeting key as the context id.
  - It allocates a map on each call.

### 3.2 JavaScript server and web: `@openfeature/open-telemetry-hooks` 1.0.0

- The package has one codebase for both SDKs.
  ([README](https://github.com/open-feature/js-sdk-contrib/blob/open-telemetry-hooks-v1.0.0/libs/hooks/open-telemetry/README.md),
  [package.json](https://github.com/open-feature/js-sdk-contrib/blob/open-telemetry-hooks-v1.0.0/libs/hooks/open-telemetry/package.json))
  - Since 1.0.0 it depends on `@openfeature/core` rather than the server SDK.
  - Its hooks return nothing synchronously, which fits both the web SDK's
    `Hook` type (synchronous) and the server SDK's.
    ([web hook.ts](https://github.com/open-feature/js-sdk/blob/web-sdk-v1.10.0/packages/web/src/hooks/hook.ts),
    [server hook.ts](https://github.com/open-feature/js-sdk/blob/server-sdk-v1.23.0/packages/server/src/hooks/hook.ts))
    This fit is my reading of the types; the README does not mention the web.
- **The hooks** ([tracing-hooks.ts](https://github.com/open-feature/js-sdk-contrib/blob/open-telemetry-hooks-v1.0.0/libs/hooks/open-telemetry/src/lib/traces/tracing-hooks.ts)):

  | Hook | What it emits |
  |---|---|
  | **`EventHook`** | A log record `{eventName: 'feature_flag.evaluation', attributes}`, emitted through `@opentelemetry/api-logs` with or without an active span. The README calls log events "the recommended approach". |
  | **`SpanEventHook`** | A span event on the active span; nothing when there is none. The README says span events are being deprecated. |
  | **`SpanHook`** | A new span `feature_flag.evaluation` per evaluation, with the attributes on it |
  | **`MetricsHook`** | §3.4 |

- **The attributes** come from `createEvaluationEvent` in `@openfeature/core`
  ([evaluation-event.ts](https://github.com/open-feature/js-sdk/blob/core-v1.12.0/packages/shared/src/telemetry/evaluation-event.ts)):
  - key, provider name, and the reason (lower case, `unknown` when missing)
  - the variant if present
  - the **value always**, with objects JSON-stringified
  - the context id, from the `contextId` metadata or else the targeting key
  - set id and version from metadata
  - on errors, `error.type` and `error.message`
- **Options** on every hook
  ([otel-hook.ts](https://github.com/open-feature/js-sdk-contrib/blob/open-telemetry-hooks-v1.0.0/libs/hooks/open-telemetry/src/lib/otel-hook.ts)):
  - `excludeAttributes`, for example to drop the value or the context id
  - `attributeMapper`, which adds attributes from the hook context and
    evaluation details
  - `eventMutator`
  - `excludeExceptions`

### 3.3 Side by side

| | Go traces hook | Go SDK helper | JS hooks (server and web) | Semconv |
|---|---|---|---|---|
| Signal | span event | (caller emits) | log event, span event, or span | log event |
| Value when variant present | always | omitted | always (excludable) | opt-in |
| Context id | always (targeting key) | always (targeting key) | if present (excludable) | recommended |
| Error message attribute | `error.message` | `error.message` | `error.message` | `feature_flag.error.message` |
| Leave attributes out | no | n/a | yes | — |

### 3.4 Metrics hooks (OpenFeature's, not OpenTelemetry's)

- Both languages implement the 2023
  [metrics OFEP](https://github.com/open-feature/ofep/blob/main/OFEP/metric-hooks.md)
  (Approved) with four instruments:
  - `feature_flag.evaluation_requests_total`
  - `feature_flag.evaluation_success_total`
  - `feature_flag.evaluation_error_total`
  - `feature_flag.evaluation_active_count`
- Each carries `feature_flag.key` and `feature_flag.provider.name`. The
  success counter adds the variant and reason; the error counter adds the
  error message.
- The languages disagree on the details:
  - **Go** writes the reason under a bare `reason` key in OpenFeature's upper
    case. It writes the variant only when present, and can add dimensions from
    flag metadata.
    ([metrics.go](https://github.com/open-feature/go-sdk-contrib/blob/hooks/open-telemetry/v0.3.8/hooks/open-telemetry/pkg/metrics.go))
  - **JS** writes `feature_flag.result.reason` in upper case. When a flag has
    no variant, it puts the **stringified value** into
    `feature_flag.result.variant`.
    ([metrics-hook.ts](https://github.com/open-feature/js-sdk-contrib/blob/open-telemetry-hooks-v1.0.0/libs/hooks/open-telemetry/src/lib/metrics/metrics-hook.ts))

## 4. How realm's concepts line up (analysis for the grilling tickets)

realm's facts come from `docs/design/targeting.md` ("Rule ids and exposure")
and `docs/design/evaluation.md` on `master`.

| realm | Standard home | Fit |
|---|---|---|
| flag key | `feature_flag.key` | exact |
| "realm" | `feature_flag.provider.name` | exact |
| chamber path (the flag's serving chamber) | `feature_flag.set.id` | good: a "flag set" is a group of related flags, and the semconv example `service1/dev` is path-shaped |
| revision (`X-Realm-Revision`) | `feature_flag.version` / metadata `version` | good: "any stable value which uniquely identifies the ruleset", for the flag or the flag set. realm's revision is per chamber, so any write to the chamber changes it. |
| served value | `feature_flag.result.value` | exact, but only *conditionally required* when there is no variant, and *opt-in* once one is supplied |
| rule id / `#n` / `default` (the `rule` of `realm.flag.evaluations`) | **none** | A variant names a value, and several rules can serve one value. Putting the rule in `variant` would bend the definition; nothing else in either standard carries it. |
| rule matched, no rollout | reason `targeting_match` | exact |
| rule matched and bucketed into its rollout | reason `split` (pseudorandom) | good; the standards don't say which wins when a rule both targets and splits |
| no rule applied | reason `default` | exact |
| targeting turned off (`pausedTargeting`) | reason `disabled` | good ("disabled in the management system"), though the value served is the flag's default |
| flag with no targeting | reason `static` | exact |
| **context a rollout left out** (falls through) | **none** | Its record carries whatever served it next (`targeting_match` or `default`). Neither standard has a control or holdout concept apart from variants. |
| caller's default: missing flag, wrong type, unknown flag type, no snapshot yet | `error` + `error.type` `flag_not_found`, `type_mismatch`, `parse_error`/`general`, `provider_not_ready` | good |
| `BrowserClient` source `cache` | reason `cached` (or `stale`) | candidate |
| context key | `feature_flag.context.id` | recommended only, so leaving it out by default conforms. OpenFeature's hooks fill it from the targeting key by default: always in Go, excludable in JS. |
| `realm.flag.evaluations{flag, path, rule}` | no semconv metric; OpenFeature's counters use `feature_flag.key`, `feature_flag.provider.name`, variant, reason | realm's counter uses its own attribute names; the standards offer names for `flag` and (arguably) `path`, but none for `rule` |

Facts that bear on the open tickets:

- **[#280](https://github.com/steviebps/realm/issues/280), the rollout's
  control group.** The standard record cannot tell a context a rollout left
  out from one its rule never matched. A realm attribute of its own, or a
  `variant` that names a cohort rather than a value, would be needed.
- **[#279](https://github.com/steviebps/realm/issues/279), volume and
  allocations.**
  - The convention is one log event per evaluation, repeats included.
  - The Logs API's `Enabled` lets a getter skip building the record when
    nothing listens. Go has it; the JS compliance cell is blank.
  - The ready-made helpers allocate a map per event (Go) or an object per
    event (JS).
- **[#281](https://github.com/steviebps/realm/issues/281), the phase.**
  `feature_flag.version` is the standard's only ruleset-identity slot, and
  nothing in either standard names a rollout step or its percentage.
- **[#282](https://github.com/steviebps/realm/issues/282), the browser.**
  - OFREP's response carries `reason`, `variant`, and telemetry `metadata`.
    It is the shape OpenFeature's web providers and the JS hooks expect.
  - realm's evaluate response carries only `type` and `value`.
  - In a browser, `SpanEventHook` records nothing without an active span.
    `EventHook` needs a logs SDK in the page.
- **[#278](https://github.com/steviebps/realm/issues/278), OpenFeature or
  realm's own instrumentation.**
  - The Go hook cannot leave out the context id or the value, and records no
    log events.
  - The JS hooks can do both, but depend on `@opentelemetry/api` (and
    `api-logs`).
  - Neither hook carries a rule or cohort unless the provider puts it in flag
    metadata and the user maps it with `attributeMapper` (JS) or
    `With…AttributeSetter` (Go).

## Sources

- OpenTelemetry semantic conventions v1.46.0:
  - [feature-flags-events.md](https://github.com/open-telemetry/semantic-conventions/blob/v1.46.0/docs/feature-flags/feature-flags-events.md)
  - [events.yaml](https://github.com/open-telemetry/semantic-conventions/blob/v1.46.0/model/feature-flags/events.yaml)
  - [registry.yaml](https://github.com/open-telemetry/semantic-conventions/blob/v1.46.0/model/feature-flags/registry.yaml)
  - [deprecated feature-flag attributes](https://github.com/open-telemetry/semantic-conventions/blob/v1.46.0/model/feature-flags/deprecated/registry-deprecated.yaml)
  - [deprecated error attributes](https://github.com/open-telemetry/semantic-conventions/blob/v1.46.0/model/error/deprecated/registry-deprecated.yaml)
  - [CHANGELOG](https://github.com/open-telemetry/semantic-conventions/blob/v1.46.0/CHANGELOG.md)
  - [v1.28.0 spans page](https://github.com/open-telemetry/semantic-conventions/blob/v1.28.0/docs/feature-flags/feature-flags-spans.md)
  - PRs [#2277](https://github.com/open-telemetry/semantic-conventions/pull/2277)
    and [#3308](https://github.com/open-telemetry/semantic-conventions/pull/3308)
  - issues [#3409](https://github.com/open-telemetry/semantic-conventions/issues/3409),
    [#3452](https://github.com/open-telemetry/semantic-conventions/issues/3452),
    [#4035](https://github.com/open-telemetry/semantic-conventions/issues/4035),
    [#1149](https://github.com/open-telemetry/semantic-conventions/issues/1149), and
    [#4401](https://github.com/open-telemetry/semantic-conventions/issues/4401)
- OpenTelemetry specification v1.63.0:
  - [maturity levels](https://github.com/open-telemetry/opentelemetry-specification/blob/v1.63.0/specification/maturity-levels.md)
  - [logs API](https://github.com/open-telemetry/opentelemetry-specification/blob/v1.63.0/specification/logs/api.md)
  - [logs data model](https://github.com/open-telemetry/opentelemetry-specification/blob/v1.63.0/specification/logs/data-model.md)
  - [logs SDK](https://github.com/open-telemetry/opentelemetry-specification/blob/v1.63.0/specification/logs/sdk.md)
  - [trace API](https://github.com/open-telemetry/opentelemetry-specification/blob/v1.63.0/specification/trace/api.md)
  - [OTEP 4430](https://github.com/open-telemetry/opentelemetry-specification/blob/v1.63.0/oteps/4430-span-event-api-deprecation-plan.md)
  - [compliance matrix](https://github.com/open-telemetry/opentelemetry-specification/blob/v1.63.0/spec-compliance-matrix.md)
- OpenTelemetry Go
  [CHANGELOG v1.48.0](https://github.com/open-telemetry/opentelemetry-go/blob/v1.48.0/CHANGELOG.md).
  OpenTelemetry JS
  [api CHANGELOG](https://github.com/open-telemetry/opentelemetry-js/blob/main/api/CHANGELOG.md)
  and [CHANGELOG](https://github.com/open-telemetry/opentelemetry-js/blob/main/CHANGELOG.md).
- OpenFeature specification v0.9.0:
  - [types.md](https://github.com/open-feature/spec/blob/v0.9.0/specification/types.md)
  - [02-providers.md](https://github.com/open-feature/spec/blob/v0.9.0/specification/sections/02-providers.md)
  - [04-hooks.md](https://github.com/open-feature/spec/blob/v0.9.0/specification/sections/04-hooks.md)
  - [06-tracking.md](https://github.com/open-feature/spec/blob/v0.9.0/specification/sections/06-tracking.md)
  - [Appendix D](https://github.com/open-feature/spec/blob/v0.9.0/specification/appendix-d-observability.md)
  - [glossary](https://github.com/open-feature/spec/blob/v0.9.0/specification/glossary.md)
  - issues [#370](https://github.com/open-feature/spec/issues/370) and
    [#371](https://github.com/open-feature/spec/issues/371)
  - [metrics OFEP](https://github.com/open-feature/ofep/blob/main/OFEP/metric-hooks.md)
- OFREP:
  - [openapi.yaml](https://github.com/open-feature/protocol/blob/main/service/openapi.yaml)
  - [ADR 0008](https://github.com/open-feature/protocol/blob/main/service/adrs/0008-sse-for-bulk-evaluation-changes.md)
  - [ADR 0009](https://github.com/open-feature/protocol/blob/main/service/adrs/0009-local-storage-for-static-context-providers.md)
- OpenFeature Go:
  - [traces.go](https://github.com/open-feature/go-sdk-contrib/blob/hooks/open-telemetry/v0.3.8/hooks/open-telemetry/pkg/traces.go)
  - [metrics.go](https://github.com/open-feature/go-sdk-contrib/blob/hooks/open-telemetry/v0.3.8/hooks/open-telemetry/pkg/metrics.go)
  - [CHANGELOG](https://github.com/open-feature/go-sdk-contrib/blob/hooks/open-telemetry/v0.3.8/hooks/open-telemetry/CHANGELOG.md)
  - [go-sdk telemetry.go](https://github.com/open-feature/go-sdk/blob/v1.20.1/openfeature/telemetry/telemetry.go)
- OpenFeature JS:
  - [README](https://github.com/open-feature/js-sdk-contrib/blob/open-telemetry-hooks-v1.0.0/libs/hooks/open-telemetry/README.md)
  - [tracing-hooks.ts](https://github.com/open-feature/js-sdk-contrib/blob/open-telemetry-hooks-v1.0.0/libs/hooks/open-telemetry/src/lib/traces/tracing-hooks.ts)
  - [metrics-hook.ts](https://github.com/open-feature/js-sdk-contrib/blob/open-telemetry-hooks-v1.0.0/libs/hooks/open-telemetry/src/lib/metrics/metrics-hook.ts)
  - [otel-hook.ts](https://github.com/open-feature/js-sdk-contrib/blob/open-telemetry-hooks-v1.0.0/libs/hooks/open-telemetry/src/lib/otel-hook.ts)
  - [core evaluation-event.ts](https://github.com/open-feature/js-sdk/blob/core-v1.12.0/packages/shared/src/telemetry/evaluation-event.ts)
