# How monitoring tools attribute outcomes to the flag values served

Research for [#276](https://github.com/steviebps/realm/issues/276), part of the map
[#274](https://github.com/steviebps/realm/issues/274). Gathered on 2026-12-14
from primary sources: each vendor's own documentation, and, where the docs
were silent, the vendor's own source code. Every source was read on
2026-12-14; the [Sources](#sources) table gives each URL, and a version or
release date where the source has one. This branch is never merged.

What OpenTelemetry and OpenFeature define is covered by the sibling research
for [#275](https://github.com/steviebps/realm/issues/275)
([findings](https://github.com/steviebps/realm/blob/research/otel-openfeature-flag-evaluations/research/otel-openfeature-flag-evaluations.md));
this file only restates what the vendor findings depend on. Sections 1 to 4
report what the sources say. Section 5 is analysis for the grilling tickets,
not a decision.

## The answer in brief

- **No tool listed reads OpenTelemetry's `feature_flag.*` conventions
  specially.** No vendor doc read documents any handling of the
  `feature_flag.evaluation` event or its attributes; Datadog's OpenTelemetry
  mapping and Sentry's OTLP page, for example, do not mention them
  ([S39], [S57]). Each tool stores them as ordinary attributes: as useful
  as any other attribute, and no more.
- **Every tool can filter, and nearly every one can group, by an attribute of
  the record that carries the outcome** (a span, a log record, a RUM event):
  TraceQL, LogQL, Honeycomb's GROUP BY, NRQL's FACET, Datadog's Trace
  Explorer and span-based metrics, Dynatrace's DQL, Elasticsearch labels,
  Sentry's Trace Explorer. The exception is Jaeger: it finds traces by span
  and resource attributes, but its performance view cannot group by a
  custom attribute ([S22], [S24]).
- **A flag recorded on a separate record cannot be grouped with the outcome
  without a join**, and joins are rare and limited: NRQL's subquery joins
  cannot be used in alert conditions ([S27]); Jaeger matches span and
  resource attributes only ([S24]); TraceQL can read span events (`event.`
  scope) but not log records ([S5]). OpenTelemetry's flag record is a
  **log-based** event (its span event was removed in v1.29.0), and its
  span-event API is being deprecated ([S1], [S2], [S3]). OpenFeature's
  JavaScript hooks record a log event, a span event, a span of its own, or
  counters, never an attribute of the active span ([S4]). So the
  semantic-convention event alone answers "what was this trace served" in
  tools that link logs to traces, but not "split the error rate by the
  value served".
- **The two vendors with flag features put flags on the outcome record, one
  attribute per flag key.** Datadog RUM stores `@feature_flags.<key>` on
  view and error events ([S33], [S34]); Sentry stores
  `flag.evaluation.<key>` on the active span (up to 10) and the last 100
  evaluations on error events ([S55], [S56]). Sentry takes **booleans
  only** ([S52], [S55]); Datadog refuses flag names containing `.`, `:`,
  `-`, `=`, or spaces, among others ([S32]).
- **Cardinality bites in two places.** Metric stores price or cap distinct
  label combinations (Mimir 150,000 series per tenant and 30 labels per
  series by default; New Relic 100,000 series per metric per day by default;
  Datadog bills each tag-value combination; Dynatrace 1,000,000 tuples per
  metric per 30 days), so a *value* label on a string or `custom` flag is
  risky where a *rule* label is bounded. Event stores price *fields*
  instead: Elasticsearch maps 1,000 fields per index by default, New Relic
  keeps 128 attributes per OTLP record, Honeycomb 2,000 fields per event,
  Sentry 10 flags per span. One attribute per flag key spends one field per
  flag.
- **Browser monitoring:** only Datadog (`addFeatureFlagEvaluation(key,
  value)`, any JSON value, kept per view) and Sentry
  (`addFeatureFlag(name, boolean)`) have flag APIs. New Relic
  (`setCustomAttribute`), Dynatrace (`sendEvent`,
  `sendSessionPropertyEvent`), Elastic (`addLabels`), and Grafana Faro
  (`setSession` attributes, which its docs suggest for flags; strings only)
  take generic attributes; Honeycomb's web SDK is OpenTelemetry. Every one
  can be fed by an SDK with no runtime dependencies, through a callback the
  application wires, and most through a page global (`window.DD_RUM`,
  `newrelic`, `dynatrace`, `window.faro`).
- **PagerDuty reads no telemetry.** Flag context reaches an incident only if
  the alerting tool's query grouped by the flag attribute and its PagerDuty
  event carries the group's values in `custom_details` (Datadog
  `{{key.name}}`, Grafana's labels in `custom_details.firing`, New Relic
  `accumulations.tag.<facet>`, Honeycomb's per-group triggers). Event
  Orchestration can then route or extract on `event.custom_details.*`
  ([S59], [S60]).

## Comparison

"Reads `feature_flag.*`" means the tool does something with OpenTelemetry's
flag conventions beyond storing them as attributes. Each cell is cited in
the tool's section below.

| Tool | Reads `feature_flag.*` | Filter / group by an attribute | Where a flag would sit next to the outcome | Browser (RUM) path | Fed with no runtime dependency | Limits that bite |
|---|---|---|---|---|---|---|
| **Grafana Tempo** | No | TraceQL filters any `span.`, `resource.`, `event.` attribute; TraceQL metrics group `by (span.x)` | Span attribute, or span event | (Faro) | OTLP | Span-metrics `dimensions` multiply active series |
| **Grafana Loki** | No | LogQL label filters; OTLP log attributes become structured metadata, returned as labels | The `feature_flag.evaluation` log event; Faro events (`kind=event`) | Faro events | OTLP | 15 labels per series, 5,000 streams per tenant; structured metadata 128 entries, 64 KB per line |
| **Grafana Mimir** | No | PromQL by label | Metric label | — | OTLP | 150,000 series per tenant, 30 labels per series |
| **Grafana Faro** (RUM) | No | (in Loki) | Session or event attributes | No flag API; docs suggest `setSession` attributes for a flag | `window.faro` (default) | Event attributes are strings only |
| **Honeycomb** | No | Any field, GROUP BY any field, "no matter how high its cardinality" | Span field | Honeycomb Web wraps the OpenTelemetry JS SDK | OpenTelemetry API | 2,000 fields per event; triggers evaluate at most 1,000 groups |
| **Jaeger** | No | Find traces by span and resource attributes; the performance view cannot group by custom attributes | Span attribute (search only) | None | OTLP (traces only) | — |
| **New Relic** | No | NRQL `WHERE` / `FACET` (≤ 5,000 facets); joins cannot be used in alerts | Span attribute (span events go to `SpanEvent`) | No flag API; `setCustomAttribute` stays on every later event until reload | `newrelic` global | 128 attributes per OTLP record; 100,000 series per metric per day (up to 1,000,000), 15,000,000 per account |
| **Datadog** | No | Trace Explorer filters any tag; span-based metrics group by any tag (billed as custom metrics) | Span tag; RUM `@feature_flags.<key>` on view and error events | `addFeatureFlagEvaluation(key, value)` | `window.DD_RUM` (CDN installs) | Each tag-value combination is a billed custom metric; flag names may not contain `.` `:` `-` `=` spaces and more |
| **Dynatrace** | No | DQL `fetch spans` reads any stored span attribute; `makeTimeseries` groups by any | Span attribute (all captured unless blocked) | No flag API; `sendEvent` (`event_properties.*`), `sendSessionPropertyEvent` | `dynatrace` global | Metrics: 50 dimensions per data point, 1,000,000 tuples per metric per 30 days |
| **Elastic** | No | Labels and `attributes.*` are indexed (aggregatable); APM correlations rank attributes tied to latency or failure | Span attribute (`labels.*`, or `attributes.*` OTel-native) | No flag API; `apm.addLabels` (indexed) | Callback | 1,000 fields per index by default ("mapping explosion") |
| **Sentry** | No | Trace Explorer filters and groups by custom attributes; issue search `flags` | `flag.evaluation.<key>` on the active span; last 100 flags on error events | `featureFlagsIntegration` → `addFeatureFlag(name, boolean)` | Callback (needs the Sentry client) | Booleans only; 10 flags per span; no Go SDK API |
| **PagerDuty** | n/a | Event Orchestration conditions on `event.custom_details.*` | Only what the alerting tool put in the event | — | — | The alert carries only the alerting query's groups |

## 1. OTLP-native backends

### 1.1 Grafana Tempo, Loki, Mimir, and Faro

**Tempo** (latest docs; Tempo v3.1.2 released 2026-12-10):
- TraceQL scopes attributes as `span.`, `resource.`, `event.`, `link.`, and
  `instrumentation.`; span-event attributes are queryable as `event.<attr>`
  and `event:name`, and any span attribute by equality, regex, or nil check
  ([S5]).
- TraceQL metrics (`rate`, `count_over_time`, `quantile_over_time`,
  `histogram_over_time`, `compare`, …) group with `by (...)`, for example
  `by (span.http.target)` ([S6]).
- The metrics-generator's span metrics carry `service`, `span_name`,
  `span_kind`, `status_code` by default; `dimensions` adds span attributes as
  labels, and "each dimension multiplies active series by its distinct
  values"; the docs warn against user IDs and full URLs ([S7]).
- No feature-flag handling is documented.

**Loki** (latest docs; v3.7.11 released 2026-11-27):
- OTLP: 17 default resource attributes become index labels; other resource
  attributes, scope attributes, and log-record attributes become structured
  metadata; dots become underscores ([S8]).
- Structured metadata is meant for high-cardinality data, is returned as
  labels at query time, and is capped by default at 128 entries and 64 KB
  per line ([S9], [S10]).
- Defaults: 15 label names per series, 5,000 active streams per tenant
  ([S10]).
- A log-based `feature_flag.evaluation` event lands here, not in Tempo;
  it links to its trace through trace and span IDs.

**Mimir** (v3.2.7, released 2026-11-30): defaults of 150,000 in-memory
series per tenant, 30 label names per series, label values up to 2,048
bytes ([S11]).

**Faro** (web SDK v2.16.1, released 2026-12-14), Grafana's RUM agent:
- No flag API. The session-tracking docs suggest `setSession()` to "tag the
  session with the active plan, feature flag, or experiment"; `setSession`
  replaces the session's attributes rather than merging them ([S12]).
- `pushEvent(name, attributes, domain, options)` sends events to Loki as logs
  labeled `kind=event` ([S13]); its attributes are typed
  `Record<string, string>` ([S14]).
- Faro publishes itself on `window.faro` unless `preventGlobalExposure` is
  set ([S14]).

### 1.2 Honeycomb

- Spans and logs are stored as structured events, "indexed on every field";
  "every field is available for querying" ([S17]).
- "A user may group or filter on any attribute, no matter how high its
  cardinality"; usage is not priced by unique combinations ([S15]).
- Each event may have at most 2,000 distinct fields ([S16]).
- Span events are their own events (`meta.annotation_type = span_event`),
  attached to a span. Honeycomb notes OpenTelemetry's deprecation of span
  events and supports log-based events too: a log with both a trace and a
  span ID appears on its span ([S18]).
- Browser: `@honeycombio/opentelemetry-web` wraps the OpenTelemetry JS SDK;
  no flag API is documented ([S19]).
- Triggers can GROUP BY and notify per group, but "evaluate a maximum of
  1,000 groups per query execution" ([S20]).
- Its only flag-specific integration found reads LaunchDarkly's API through
  an MCP server, not telemetry ([S21]).

### 1.3 Jaeger

- Jaeger v2 (v2.23) is built on the OpenTelemetry Collector; it takes OTLP on
  4317/4318 and stores traces only ([S22], [S23]).
- Trace search's `attributes` "are matched against span and resource
  attributes" ([S24]): not events, not logs.
- Service Performance Monitoring shows RED metrics by service, operation,
  span kind, and status; "querying custom dimensions are not supported by
  SPM and will be aggregated over" ([S22]).
- No RUM agent.

## 2. APM vendors

### 2.1 New Relic

- OTLP limits: 128 attributes per span, metric data point, or log record
  (resource 64), names to 255 characters, string values to 4,095
  ([S25]).
- OTLP spans are `Span` records; span events are `SpanEvent` records that
  reference their span by `span.id` and `trace.id` ([S26]).
- NRQL `FACET` groups by up to five attributes, 10 facets by default and at
  most 5,000; past 5,000 unique values only a subset is selected. Subquery
  joins exist, but "can't be used in alert conditions" and are limited to
  1:100 ([S27]).
- Dimensional metrics: 100,000 series per metric per day by default (raisable
  to 1,000,000), 15,000,000 per account per day; past the limit,
  pre-aggregated rollups pause, raw data is still stored ([S28]).
- Browser: no flag API. `newrelic.setCustomAttribute(name, value,
  persist)` takes a string, integer, or boolean and attaches it to PageView,
  PageAction, BrowserInteraction, JavaScriptError, AjaxRequest, and other
  events "until the page is reloaded or the attribute is manually unset"
  ([S29]). `recordCustomEvent(eventType, attributes)` sends a
  custom event ([S30]).

### 2.2 Datadog

- **RUM Feature Flag Tracking** (Browser SDK 4.25.0+):
  `datadogRum.addFeatureFlagEvaluation(key, value)`, called "each time a
  feature flag is evaluated"; data goes on view and error events by default,
  and on `vital`, `action`, `long_task`, or `resource` events with
  `trackFeatureFlagsForEvents` ([S32]).
- In the SDK the flags are one context per view, a key–value map with any
  JSON value, last write wins; they are stored as
  `@feature_flags.<feature_flag_key>` ([S34], browser-sdk v7.21.0).
- Flag names must avoid `.`, `:`, `+`, `-`, `=`, `&&`, `||`, brackets, `"`,
  `*`, `?`, `\`, and spaces; Datadog says to replace them before sending
  ([S32]).
- With the data, the RUM explorer searches and groups sessions, views, and
  errors by flag, and a per-flag page compares variants' users, errors, Core
  Web Vitals, and load time ([S33]).
- **Datadog Feature Flags** (its own flag product, built on OpenFeature)
  records exposures and evaluation metrics; for other providers the docs
  point to RUM Feature Flag Tracking ([S35]).
- **APM**: Trace Explorer filters on any tag or attribute without a facet;
  live search covers 15 minutes of all spans, indexed search what retention
  filters keep ([S36]). Span-based metrics group by any span tag,
  count all ingested spans, and are billed as custom metrics, with a warning
  against high-cardinality tags ([S37]).
- Custom metrics are counted per "unique combination of a metric's name and
  tag values"; no per-metric cap is enforced, overages are billed
  ([S38]).
- OpenTelemetry mapping docs do not mention `feature_flag.*` ([S39]).

### 2.3 Dynatrace

- OpenTelemetry span attributes are captured by default ("automatically
  captures all OpenTelemetry attributes"), with an allow-all-but-blocked or
  block-all-but-allowed preference; values over 4,096 characters are
  truncated ([S41]).
- DQL `fetch spans` reads "any span attribute stored in Grail without
  additional configuration", and `makeTimeseries` groups raw spans by any
  attribute, which "supersedes the limitation of materialized timeseries"
  ([S42]).
- OTLP metrics: 50 dimensions per data point (100 with advanced dimensions),
  1,000,000 tuples per metric and 50,000,000 for all custom metrics per 30
  days by default ([S43]).
- Browser: no flag API. The new RUM JavaScript API has `sendEvent` (keys
  must start with `event_properties.`) and `sendSessionPropertyEvent`
  (`session_properties.`), on the `dynatrace` global or the
  `@dynatrace/rum-javascript-sdk` package ([S44], [S45]).
- Dynatrace's own feature-management SDK is an OpenFeature provider; its
  docs do not say where its evaluation metrics go ([S46]).

### 2.4 Elastic

- OpenTelemetry attributes: through the classic APM intake, unmapped
  attributes go to `labels.*` (dots become underscores); through EDOT or the
  managed OTLP endpoint (recommended) they keep their names under
  `attributes.*` and `resource.attributes.*` ([S47]).
- Labels are indexed, so they can be queried and grouped; "too many unique
  user-defined labels" risks a mapping explosion, and one key may not mix
  types ([S48]). `index.mapping.total_fields.limit` defaults to
  1,000 fields per index ([S49]).
- APM correlations rank attributes statistically tied to slow or failed
  transactions ([S51]), which suits "which flag was on when it
  broke" once flags are attributes.
- Browser: no flag API. `apm.addLabels({name: value})` (string, boolean,
  number) labels transactions, errors, and spans; `setCustomContext` is not
  indexed ([S50]).

### 2.5 Sentry

- **Evaluation tracking**: integrations for LaunchDarkly, OpenFeature,
  Statsig, Unleash, and a generic `featureFlagsIntegration` whose
  `addFeatureFlag(name, value)` takes "only boolean flag evaluations"
  ([S52], [S53]). Platforms documented: JavaScript
  (browser and server runtimes), Python, Ruby, PHP, Java, Android, Apple,
  Dart; not Go or .NET ([S56]).
- In the JS SDK, non-boolean values are ignored; the scope keeps the last
  100 flags for error events, and the active span gets up to 10 as
  `flag.evaluation.<name>` attributes, later names dropped
  ([S55], sentry-javascript 11.27.0). Spans don't inherit their
  parent's evaluations ([S56]).
- On an issue, flags appear in evaluation order, with the share of users who
  got each value; issue search has a `flags` keyword ([S54]).
- "Suspect flags" and change lines on charts need **change tracking**: a
  webhook registered with the flag provider ([S54]).
- Trace Explorer filters and groups by custom attributes ([S58]).
- OTLP: traces and logs are accepted; metrics are not; the page does not
  mention `feature_flag.*` ([S57]).

## 3. Incident tools: PagerDuty

- An Events API v2 trigger has `summary`, `source`, `severity`, optional
  `component`, `group`, `class`, links, images, and free-form
  `custom_details` ([S59]).
- Event Orchestration rules match fields and `custom_details`, extract
  values with RE2 regex, rewrite summary and dedup keys, set incident custom
  fields, and route by an extracted value ([S60]).
- Flag context reaches PagerDuty only through the tool that alerts:
  - **Datadog**: multi-alert monitors expose group-by tags as `{{key.name}}`
    and a matching span's tags as `{{span.tags.key}}` in the message
    ([S40]).
  - **Grafana**: the PagerDuty receiver's default `custom_details.firing`
    lists each firing alert's labels and annotations ([S61]).
  - **New Relic**: a faceted condition's facet is available as
    `accumulations.tag.<facet>` in workflow templates ([S31]).
  - **Honeycomb**: GROUP BY triggers notify per group, up to 1,000 groups
    ([S20]).
- So the flag must be a **group-by attribute** of the alerting query (on the
  span, log, or metric the alert reads). A flag held only in separate
  evaluation events does not reach an alert.

## 4. Cardinality, side by side

| Store | What is limited | Default | Source |
|---|---|---|---|
| Mimir | Series per tenant; labels per series | 150,000; 30 | [S11] |
| Loki | Labels per series; streams per tenant; structured metadata per line | 15; 5,000; 128 entries / 64 KB | [S9], [S10] |
| Tempo span metrics | Active series = product of dimension values | (configured) | [S7] |
| Honeycomb | Fields per event; trigger groups | 2,000; 1,000 | [S16], [S20] |
| New Relic | Attributes per OTLP record; series per metric per day; facets | 128; 100,000 (to 1,000,000); 5,000 | [S25], [S28], [S27] |
| Datadog | Billed per metric × tag-value combination | none enforced | [S38] |
| Dynatrace | Dimensions per data point; tuples per metric per 30 days | 50; 1,000,000 | [S43] |
| Elasticsearch | Fields per index | 1,000 | [S49] |
| Sentry | Flags per span; per error event | 10; 100 | [S55] |

Two shapes follow:
- **Metric labels:** a value label on a string or `custom` flag has as many
  series as values. A rule label is bounded by the flag's rules, which is
  why `realm.flag.evaluations` records the rule
  (`docs/design/targeting.md`). The counter's `path` label grows with the
  chambers a path template resolves to (one per tenant, for example), which
  these limits also count.
- **Fields:** one attribute per flag key (`@feature_flags.<key>`,
  `flag.evaluation.<key>`) is cheap per value but costs a field per flag in
  Elasticsearch, New Relic, Honeycomb, and Sentry.

## 5. What this means for realm (analysis)

- **Where a record must sit to split an outcome.** Of the shapes in
  [#279](https://github.com/steviebps/realm/issues/279), only an attribute on
  the record that carries the outcome (the active span; in the browser, the
  RUM view or error) can be grouped by in every tool's ordinary UI and in
  alerts. OpenTelemetry defines no such attribute
  ([#275](https://github.com/steviebps/realm/issues/275)), so realm would
  name it, and both vendors that do this key it by flag. The
  `feature_flag.evaluation` log event remains the portable record of *what
  was served*, and suits "feature xyz was false in this trace" where logs
  link to traces.
- **Bounding the fields.** One attribute per flag read in the request keeps
  the count to the flags a code path reads; Sentry's cap (10 per span) and
  Elasticsearch's mapping limit (1,000 per index, across every flag of every
  service writing to it) show both a per-record and a per-store bound matter.
- **Flag keys are not attribute names everywhere.** Datadog refuses `-`, `.`,
  and `:` in flag names; Loki turns dots into underscores. A realm key such
  as `new-checkout` needs mapping for Datadog.
- **Browser** ([#282](https://github.com/steviebps/realm/issues/282)): every
  agent's flag or attribute API is reachable from a dependency-free SDK
  through a callback the application wires, and OpenTelemetry for the web
  (Honeycomb's SDK) through a structurally typed span or tracer, as the
  TypeScript `ServerClient` already takes a structural `meter`. Datadog's
  flags are kept per view, New Relic's attributes until reload, Faro's per
  session. Sentry's takes booleans only, so string, number, and `custom`
  flags cannot use its flag feature.
- **Consumer-emitted outcomes.** realm can annotate the active span, but a
  counter or event the application emits itself (a conversion) carries a
  cohort only if the application adds it, which is what
  [#283](https://github.com/steviebps/realm/issues/283) would let it do.
- **No change markers has a cost.** Sentry's "suspect flags" and change lines
  on charts need a provider webhook; without one, realm users get Sentry's
  flag table and distributions, not its suspect-flag highlighting.

## Sources

All read on 2026-12-14. Vendor documentation sites are unversioned; where a
tool has releases, the latest release and its date are given.

| Id | Source | Version / date |
|---|---|---|
| S1 | [OpenTelemetry: feature flag events](https://opentelemetry.io/docs/specs/semconv/feature-flags/feature-flags-events/), [model](https://github.com/open-telemetry/semantic-conventions/blob/main/model/feature-flags/events.yaml) | semconv v1.46.0, 2026-12-14 |
| S2 | [OpenTelemetry: semconv CHANGELOG](https://github.com/open-telemetry/semantic-conventions/blob/main/CHANGELOG.md) (span event removed v1.29.0; release candidate v1.35.0) | 2026-12-14 |
| S3 | [OpenTelemetry blog: Deprecating Span Events API](https://opentelemetry.io/blog/2026/deprecating-span-events/) | 2026 |
| S4 | [OpenFeature `@openfeature/open-telemetry-hooks` README](https://github.com/open-feature/js-sdk-contrib/blob/main/libs/hooks/open-telemetry/README.md) | `main`, 2026-12-14 |
| S5 | [Tempo: construct TraceQL queries](https://grafana.com/docs/tempo/latest/traceql/construct-traceql-queries/) | Tempo v3.1.2 (2026-12-10) |
| S6 | [Tempo: TraceQL metrics queries](https://grafana.com/docs/tempo/latest/metrics-from-traces/metrics-queries/) | latest |
| S7 | [Tempo: span metrics processor](https://grafana.com/docs/tempo/latest/metrics-from-traces/span-metrics/span-metrics-metrics-generator/) | latest |
| S8 | [Loki: ingesting OpenTelemetry logs](https://grafana.com/docs/loki/latest/send-data/otel/) | Loki v3.7.11 (2026-11-27) |
| S9 | [Loki: structured metadata](https://grafana.com/docs/loki/latest/get-started/labels/structured-metadata/) | latest |
| S10 | [Loki configuration reference](https://github.com/grafana/loki/blob/main/docs/sources/shared/configuration.md) (`max_label_names_per_series`, `max_global_streams_per_user`, `max_structured_metadata_entries_count`) | `main` |
| S11 | [Mimir config descriptor](https://github.com/grafana/mimir/blob/main/cmd/mimir/config-descriptor.json) (rendered at [configuration parameters](https://grafana.com/docs/mimir/latest/configure/configuration-parameters/)) | Mimir 3.2.7 (2026-11-30) |
| S12 | [Faro: session tracking](https://grafana.com/docs/grafana-cloud/monitor-applications/frontend-observability/instrument/session-tracking/) | latest |
| S13 | [Faro: send custom events](https://grafana.com/docs/grafana-cloud/monitor-applications/frontend-observability/instrument/custom-signals/events/) | latest |
| S14 | Faro source: [`EventAttributes`](https://github.com/grafana/faro-web-sdk/blob/main/packages/core/src/api/events/types.ts), [global registration](https://github.com/grafana/faro-web-sdk/blob/main/packages/core/src/sdk/faroGlobalObject.ts), [`defaultGlobalObjectKey`](https://github.com/grafana/faro-web-sdk/blob/main/packages/core/src/config/const.ts) | v2.16.1 (2026-12-14) |
| S15 | [Honeycomb: high cardinality](https://docs.honeycomb.io/get-started/observability/concepts/high-cardinality/) | — |
| S16 | [Honeycomb: organizing data](https://docs.honeycomb.io/get-started/best-practices/organizing-data/) | — |
| S17 | [Honeycomb: traces, metrics, and logs](https://docs.honeycomb.io/get-started/honeycomb/traces-metrics-logs/) | — |
| S18 | [Honeycomb: add context (span events, log-based events)](https://docs.honeycomb.io/send-data/standardize/add-context) | — |
| S19 | [Honeycomb: get started for web](https://docs.honeycomb.io/get-started/start-building/application/web/) | — |
| S20 | [Honeycomb: create triggers](https://docs.honeycomb.io/notify/triggers/create/) | — |
| S21 | [Honeycomb: LaunchDarkly connector](https://docs.honeycomb.io/investigate/canvas/connectors/launchdarkly/) | — |
| S22 | [Jaeger: Service Performance Monitoring](https://www.jaegertracing.io/docs/latest/architecture/spm/) | Jaeger v2.23 (2026-11-05) |
| S23 | [Jaeger: APIs](https://www.jaegertracing.io/docs/latest/architecture/apis/) | v2.23 |
| S24 | [Jaeger API v3 `query_service.proto`](https://github.com/jaegertracing/jaeger-idl/blob/main/proto/api_v3/query_service.proto) | `main` |
| S25 | [New Relic: OTLP endpoint best practices](https://docs.newrelic.com/docs/opentelemetry/best-practices/opentelemetry-otlp/) | — |
| S26 | [New Relic: OpenTelemetry traces](https://docs.newrelic.com/docs/opentelemetry/best-practices/opentelemetry-best-practices-traces/) | — |
| S27 | [New Relic: NRQL syntax (FACET, JOIN)](https://docs.newrelic.com/docs/nrql/nrql-syntax-clauses-functions/) | — |
| S28 | [New Relic: cardinality management](https://docs.newrelic.com/docs/data-apis/ingest-apis/metric-api/cardinality-management/) | — |
| S29 | [New Relic: `setCustomAttribute`](https://docs.newrelic.com/docs/browser/new-relic-browser/browser-apis/setcustomattribute/) | — |
| S30 | [New Relic: `recordCustomEvent`](https://docs.newrelic.com/docs/browser/new-relic-browser/browser-apis/recordcustomevent/) | — |
| S31 | [New Relic: workflow variables](https://docs.newrelic.com/docs/alerts/get-notified/custom-variables-alert-event-workflows/) | — |
| S32 | [Datadog: RUM feature flag tracking setup](https://docs.datadoghq.com/real_user_monitoring/feature_flag_tracking/setup/) | — |
| S33 | [Datadog: RUM feature flag tracking](https://docs.datadoghq.com/real_user_monitoring/feature_flag_tracking/) | — |
| S34 | Datadog browser-sdk source: [`featureFlagContext.ts`](https://github.com/DataDog/browser-sdk/blob/main/packages/browser-rum-core/src/domain/contexts/featureFlagContext.ts), [`rumPublicApi.ts`](https://github.com/DataDog/browser-sdk/blob/main/packages/browser-rum-core/src/boot/rumPublicApi.ts); [CDN global](https://docs.datadoghq.com/real_user_monitoring/application_monitoring/browser/advanced_configuration/?tab=cdnasync) | v7.21.0 (2026-12-11) |
| S35 | [Datadog: Feature Flags](https://docs.datadoghq.com/feature_flags/) | — |
| S36 | [Datadog: Trace Explorer](https://docs.datadoghq.com/tracing/trace_explorer/) | — |
| S37 | [Datadog: generate metrics from spans](https://docs.datadoghq.com/tracing/trace_pipeline/generate_metrics/) | — |
| S38 | [Datadog: custom metrics](https://docs.datadoghq.com/metrics/custom_metrics/) | — |
| S39 | [Datadog: OpenTelemetry semantic mapping](https://docs.datadoghq.com/opentelemetry/mapping/semantic_mapping/) | — |
| S40 | [Datadog: monitor template variables](https://docs.datadoghq.com/monitors/notify/variables/) | — |
| S41 | [Dynatrace: OpenTelemetry configuration (attribute capturing)](https://docs.dynatrace.com/docs/ingest-from/opentelemetry/getting-started/configuration) | — |
| S42 | [Dynatrace: advanced tracing analytics](https://docs.dynatrace.com/docs/observe/application-observability/distributed-tracing/advanced-tracing-analytics) | — |
| S43 | [Dynatrace: about OTLP metrics ingest](https://docs.dynatrace.com/docs/ingest-from/opentelemetry/otlp-api/ingest-otlp-metrics/about-metrics-ingest) | — |
| S44 | [Dynatrace: new RUM JavaScript API](https://docs.dynatrace.com/docs/observe/digital-experience/rum/web-frontends/new-javascript-api) | — |
| S45 | [Dynatrace: RUM JavaScript SDK overview](https://docs.dynatrace.com/javascriptapi/doc-latest/documents/rum-javascript-sdk_Documentation.RUM_JavaScript_SDK_Overview.html) | RUM JavaScript API 1.353.1 |
| S46 | [Dynatrace: feature management JavaScript SDK](https://docs.dynatrace.com/latest/operate/feature-management/sdks/javascript) | — |
| S47 | [Elastic: OpenTelemetry attributes](https://www.elastic.co/docs/solutions/observability/apm/opentelemetry/attributes) | — |
| S48 | [Elastic: metadata (labels, custom context)](https://www.elastic.co/docs/solutions/observability/apm/metadata) | — |
| S49 | [Elasticsearch: mapping limit settings](https://www.elastic.co/docs/reference/elasticsearch/index-settings/mapping-limit) | — |
| S50 | [Elastic RUM agent API](https://www.elastic.co/docs/reference/apm/agents/rum-js/agent-api) | — |
| S51 | [Elastic: latency and failure correlations](https://www.elastic.co/docs/solutions/observability/apm/find-transaction-latency-failure-correlations) | — |
| S52 | [Sentry: JavaScript feature flags](https://docs.sentry.io/platforms/javascript/feature-flags/) | — |
| S53 | [Sentry: generic feature flags integration](https://docs.sentry.io/platforms/javascript/configuration/integrations/featureflags/) | — |
| S54 | [Sentry: feature flags on issues](https://docs.sentry.io/product/issues/issue-details/feature-flags/) | — |
| S55 | [sentry-javascript `featureFlags.ts`](https://github.com/getsentry/sentry-javascript/blob/develop/packages/core/src/utils/featureFlags.ts); [span data conventions](https://develop.sentry.dev/sdk/telemetry/traces/span-data-conventions/) | 11.27.0 (2026-12-11) |
| S56 | [sentry-docs: evaluation tracking per platform](https://github.com/getsentry/sentry-docs/tree/master/platform-includes/feature-flags/evaluation-tracking-index) (Apple page: 10 flags per span, no inheritance) | `master` |
| S57 | [Sentry: OTLP](https://docs.sentry.io/concepts/otlp/) | — |
| S58 | [Sentry: Trace Explorer](https://docs.sentry.io/product/explore/trace-explorer/) | — |
| S59 | [PagerDuty: send an alert event (Events API v2)](https://docs.pagerduty.com/developer/send-alert-event) | — |
| S60 | [PagerDuty: Event Orchestration](https://docs.pagerduty.com/ai-automation/aiops/event-orchestration) | — |
| S61 | Grafana alerting source: [PagerDuty receiver defaults](https://github.com/grafana/alerting/blob/main/receivers/pagerduty/v1/config.go), [`__text_alert_list`](https://github.com/grafana/alerting/blob/main/templates/default_template.go) | `main` |
