# Monitoring: the flag values realm served

A monitoring tool can answer "feature xyz was false when checkout broke", or
split an error rate by a rollout's cohort, only when the flag is an attribute
of the record that carries the outcome: in practice, the span that served the
request. A separate event (OpenTelemetry's log-based
`feature_flag.evaluation`, a span event, a span of its own) needs a join,
which most tools and every alert lack. So the Go SDK and the TypeScript
`ServerClient` set each value they serve on the active span. The
`BrowserClient` is a separate question
([#282](https://github.com/steviebps/realm/issues/282)).

This document grows with the decisions of the
[monitoring map](https://github.com/steviebps/realm/issues/274).

## Served values on spans

### What a span gets

For each flag a getter serves (a value, never the caller's fallback), while
the span records:

| Attribute | Holds | For |
|---|---|---|
| `realm.rule.<name>` | the rule that served the value: its id, its position (`#2`) when it has none, or `default` | every flag |
| `realm.flag.<name>` | the value served | boolean and number flags |

`<name>` is the flag key with every character (code point) outside `A-Z`,
`a-z`, `0-9`, and `_` replaced by `_`: `checkout-v2` sets
`realm.flag.checkout_v2`. Datadog and Elasticsearch read a dot as nesting,
TraceQL and NRQL need a name with `-` quoted, and Loki rewrites dots, so the
names avoid all of them. Keys that differ only in those characters share
attributes, and the one read last wins.

The rule is named exactly as `realm.flag.evaluations` names it
([targeting.md](targeting.md#rule-ids-and-exposure)), so a span's cohort
joins the counter's. The two attributes are in separate namespaces
(`realm.rule.` and `realm.flag.`) rather than `realm.flag.<name>` and
`realm.flag.<name>.rule`, because a store that maps dotted names to objects
(Elasticsearch) refuses a name that is both a value and a parent.

OpenTelemetry has no span attribute for flags: its convention is the
log-based event, one flag per record. So the names are realm's own.

### What a span never gets

- **String and custom values.** They can be large or sensitive. The rule
  names them: a rule serves one value, which the chamber's history holds.
- **The context key and attributes.** Never, and nothing turns them on: the
  application holds its context and can set what it chooses on its own span.
- **The chamber's path and revision.** The application reads them with
  `ChamberPath(ctx)` and `Revision(ctx)` (Go), or `chamberPath()` and
  `revision()` (TypeScript), and `realm.flag.evaluations` carries the path.
  Whether a span carries the revision, to tell one phase of a rollout from
  the next, is [#281](https://github.com/steviebps/realm/issues/281)'s.
- **A reason.** The rule is the reason. How a record tells a context a
  rollout left out from one its rule never matched is
  [#280](https://github.com/steviebps/realm/issues/280)'s.

### When

Every getter call that serves a value, on the span active at that call: in
Go, the span of the getter's `context.Context`; in TypeScript, the
`trace.getActiveSpan()` of the `trace` option. Setting a name again replaces
it, so an exported span holds each flag it read once, with the last value
served; a request that pins its chamber (`NewContextWithEvaluation`, `pin`)
reads one value of each flag. The TypeScript `allFlags` and `initialState`
set nothing, as they count nothing.

### Turning it on and off

- **Go:** always on, through the span in the getter's context; no
  `RealmOption`. A span that does not record (sampled out, or none at all)
  gets nothing, so sampling decides. An application that must keep realm's
  attributes off a span reads with a context whose span does not record:
  `trace.ContextWithSpanContext(ctx, trace.SpanContextFromContext(ctx))`
  keeps the trace and drops the recording.
- **TypeScript:** on when the `ServerClient` is given `trace` (from
  `@opentelemetry/api`, typed structurally as the parts realm calls, as
  `meter` is), so the package keeps no runtime dependency.

Only the flags a request reads are set, two attributes each at most.
OpenTelemetry's SDKs keep 128 attributes per span by default
(`OTEL_SPAN_ATTRIBUTE_COUNT_LIMIT`), and New Relic 128 per record, so a
request that reads many flags can crowd out attributes set after them.

### What it costs

A getter asks whether the span records before anything else; when it does
not, a read does no more than before, and allocates nothing. Each view finds
a flag's attributes, for its default and each of its rules, on the flag's
first read from it, with the flag's counters (`pkg/evaluations.go`,
`src/spans.ts`), so a recording read hands the span attributes it already
holds and allocates nothing in realm; the span copies them. The
OpenTelemetry Go SDK appends attributes and drops repeats when it exports,
until a span reaches its attribute limit: from then on, each further set
removes repeats first, which allocates. Read a flag once per request rather
than in a loop.

### realm.flag.evaluations

Unchanged. The counter answers "how many contexts did each rule serve",
cheaply and in aggregate; span attributes answer "what was this request
served", next to its outcome. Both name the rule the same way.

### The contract

`sdk/conformance/spans.json` holds the attribute names, the key mapping, and
which values are set; the Go SDK (`pkg/spans_test.go`) and the TypeScript
`ServerClient` (`test/spans.test.ts`) both run it.
