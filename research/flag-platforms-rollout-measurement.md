# How flag platforms let users measure a rollout's effect

Research for [#277](https://github.com/steviebps/realm/issues/277), part of the map
[#274](https://github.com/steviebps/realm/issues/274). Gathered on 2026-12-14
from primary sources: each platform's own documentation and the source of its
SDKs (and, where the SDK only carries what the server sends, the server). This
branch is never merged.

Sections 1 to 8 report what the sources say, one platform each. Section 9 is a
short note on the standards, which [#275](https://github.com/steviebps/realm/issues/275)
covers in depth. Section 10 lines the findings up against realm's open tickets;
it is analysis for the grilling tickets, not a decision.

Every claim cites a source by a bracketed id, such as [LD-hook]. Section 11
lists each id with its URL and date: the commit date for code (read at that
commit), and the access date (2026-12-14) for documentation pages, none of
which shows a date of its own.

Words follow realm's glossary: a **rollout** limits a rule to a percentage of
the contexts it matches; a **rollout step** changes that percentage; a
**phase** is the time a rollout holds one percentage. "Left out" means a
context the rule matched but its rollout did not take. "Never matched" means
a context whose attributes failed the rule's clauses.

## The answer in brief

- **What gets recorded.** Two families.
  - *Experimentation platforms* (LaunchDarkly, Statsig, GrowthBook, PostHog,
    and Flagsmith since its 2026 experiments) record an **exposure** per
    context: the flag, the value or variant, the context's identifier, and a
    rule or experiment id. The record goes to the vendor's own analytics store
    (or, for GrowthBook, to the application's own warehouse through a
    callback). There, outcome events are joined to exposures by the
    context's identifier.
  - *Flag-delivery platforms* (Unleash, Flagsmith's flag analytics, Flipt,
    ConfigCat) record **aggregate counts** per flag (and value), or nothing
    at all, and offer an evaluation **hook** the application uses to forward
    records itself.
  - Only **LaunchDarkly** (a span event from its OpenTelemetry hook) and
    **Flipt** (a span event and a metric on its server) write flag
    evaluations into OpenTelemetry themselves. LaunchDarkly builds its
    guarded-rollout metrics from those span events, correlated with HTTP
    route spans and exception events.
- **Left out versus never matched.** Only two platforms record the
  difference, and both only where the rollout's rule is **terminal**: the rule
  that left the context out also serves it.
  - **Statsig:** a context its rule matched but whose pass percentage left it
    out gets `false` with **that rule's id**. A context no rule matched gets
    the rule id `default`.
  - **PostHog:** the reason `out_of_rollout_bound` (as against
    `no_condition_match`). For its newer rule format, the reason code
    `rollout_miss` with the missed rule's id and type. But when a rule is set
    to `continue` past a rollout miss, PostHog does **not** report the missed
    rule.
  - **LaunchDarkly** and **ConfigCat** have no left-out set: a percentage
    split there gives every matched context one of the values.
  - **Unleash, Flagsmith, Flipt**, and **GrowthBook's plain rollout rule** let
    a left-out context fall through, as realm does. **None of them records
    anything that tells it from a context the rule never matched.**
- **The control is usually not the whole left-out remainder.** Each platform
  with a statistics engine compares the rolled-out group with a control **of
  equal size**:
  - LaunchDarkly's guarded rollouts and GrowthBook's safe rollouts serve the
    old value to a randomized share equal to the new one, so a monitored step
    can go no higher than 50%.
  - Statsig, for a step at or below 50%, takes an equal share of the failing
    contexts, chosen by the same hash.
- **Phases.** **No platform puts the rollout's percentage on its records.**
  - **Flag version on every record:** LaunchDarkly (every event and summary
    counter) and PostHog (`$feature_flag_version`). Statsig carries a
    `configVersion` too.
  - **The vendor's own change history:** Statsig lets the user pick a
    rollout stage in its console, and pools stages that only grew.
  - **An explicit phase id:** GrowthBook's experiments. But a rise in
    traffic does not start a new phase, and its safe rollouts stay in one
    phase as they ramp.
  - **Nothing on records:** Unleash, Flagsmith, Flipt, ConfigCat.
  - OpenTelemetry offers `feature_flag.version`. A flag version changes on
    *any* edit, so a version alone does not say which edits were rollout
    steps.
- **Privacy.**
  - *Local evaluation keeps the context in the process:* Unleash, ConfigCat,
    GrowthBook, Flipt's client SDKs, Flagsmith's local mode.
  - *Private attributes, stripped before sending:* LaunchDarkly, Statsig.
  - *Opt-in per flag:* Unleash's context-carrying impression events.
  - *Opt-in values:* LaunchDarkly's OpenTelemetry hook. ConfigCat advises
    sending a variation id instead of a long value.
  - *But the identifier is sent by default:* LaunchDarkly's OpenTelemetry
    hook always records the context key, and Flipt's server span always
    records the entity id. The key-based platforms cannot measure without
    it.

## Comparison

| Platform | What its SDKs record, and where | Rule on the record? | Left out vs never matched | Phase told apart by | Kept out for privacy |
|---|---|---|---|---|---|
| **LaunchDarkly** | Summary counts per flag × variation × flag version to LD. Full feature events (key, version, variation, value, reason, context) for experiment and tracked flags. OTel `feature_flag` span event: key, context key, variation index, environment, `inExperiment`, and the value only on opt-in. | In the reason (`ruleIndex`, `ruleId`) on feature events. Not on the OTel event. | No left-out set: a rollout splits every matched context among variations. Experiments: contexts outside the allocation get the control variation, are **untracked** (`inExperiment` false), and are left out of results. | **Flag version** on every event and counter. Experiment **iterations** (a change of allocation starts one). | Private attributes never sent (server SDKs). Key and kind always sent. OTel value opt-in. |
| **Statsig** | Exposure events to Statsig: `gate`, `gateValue`, `ruleID`, `configVersion`, `reason`, sync times, user. Datadog gets counts by gate name and value. | Yes: `ruleID`. | **Yes:** matched-but-failed = same `ruleID`, value `false`. Never matched = `default`. Disabled = `disabled`. | Console stages. Steps that only grow (≤50%, no rollback) are pooled. Rollback or resalt splits. `configVersion` on exposures. | `privateAttributes` stripped from logged user. Datadog counts carry no user. |
| **Unleash** | Aggregate yes/no and per-variant counts per flag per time bucket, to Unleash. App-defined impact metrics. Opt-in impression events (local only) with the full context. | No (strategy not recorded). | **No:** a strategy that leaves a context out simply doesn't enable. Both read as `enabled: false`. | Not on records. Release-plan milestones exist only on the server. Safeguards are thresholds, not cohort comparisons. | Evaluation local. No user data to Unleash. Impression events opt-in per flag. |
| **GrowthBook** | Nothing to GrowthBook. App's `trackingCallback` (experiment, variation, hash attribute and value) when a context enters an experiment. `onFeatureUsage` with `source` and `ruleId`. | `ruleId` on feature results. Experiment key on exposures. | Plain rollout rule: left-out falls through, **untracked**. Safe rollout: 50/50 control *within* coverage; the rest untracked. | Experiments: explicit **phase** index (new phase on narrowing or re-splitting). Safe rollouts ramp by coverage in phase `0`. | Warehouse-native (callback is the app's). Secure attributes hashed. Remote evaluation hides rules. |
| **Flagsmith** | Evaluation counts per feature name, to Flagsmith. Experiments (2026): `$flag_exposure` with identifier, variant, traits, experiment id, to Flagsmith's events API. Reason (`TARGETING_MATCH; segment=…`, `SPLIT; weight=…`, `DEFAULT`, `STATIC`) on the flag object, not on records. | Segment name in the reason, not recorded. | **No:** a percentage split is a segment condition. Left-out falls to the next segment or default, as `DEFAULT`. Experiments: not enrolled, no exposure. | Not on records. Flag locked while an experiment runs. | Local evaluation possible. Counts carry no identity. Analytics integrations send identity flag states. |
| **Flipt** | Server only: span event `flipt.flag_evaluation` (flag, environment, namespace, entity id, request id, match, reason, variant or boolean, segments). Counter `flipt_evaluations_results_total` by flag, match, reason, segments, value. Client SDKs: hooks only. | No (rollout rank not recorded). Segment keys are. | **No:** a threshold rollout that leaves an entity out falls through. Result `default` or a later rollout's `match`. | Not on records (no version). | Metrics carry no entity id. Span event carries it whenever set. |
| **ConfigCat** | Nothing. `onFlagEvaluated` hook (key, value, variation id, user, matched rule, matched percentage option, fetch time). Change events to Datadog and Amplitude. | In the hook (`matchedTargetingRule`), not recorded. | No left-out set: percentage options split 100% among values. | Not on records. Change annotations in the tool. | User object never leaves the app. Advises variation id over long values. |
| **PostHog** | `$feature_flag_called` to PostHog: flag, response, flag id, **flag version**, reason, request id, evaluated-at, `locally_evaluated`. New format: reason code, rule id, rule type, variant key, and a separate `$experiment_exposure`. | New format: `$feature_flag_rule_id` and `$feature_flag_rule_type`. | **Yes:** `out_of_rollout_bound` vs `no_condition_match`. New format: `rollout_miss` + rule, but only when the miss is terminal (`return_default`), not when it continues. | **`$feature_flag_version`** (the flag row's version) on every event. Experiments by start date and first exposure. | Minimal event mode strips app properties. It is its own analytics store. |

## 1. LaunchDarkly

**What the SDKs record.**

- **Analytics events to LaunchDarkly.**
  - Every evaluation feeds a **summary event**: over a `startDate`–`endDate`
    window, per flag, a counter for each (variation, flag version) pair, with
    the value and a count ([LD-events-code] L201–L235).
  - Full **feature events** carry `key`, `version`, `context`, `variation`,
    `value`, `default`, and the `reason` ([LD-events-code] L59–L80). They are
    sent only for flags in experiments and flags with detailed tracking, and
    guarded rollouts rely on them ([LD-events-doc]).
- **The reason** has a `kind` (`OFF`, `FALLTHROUGH`, `TARGET_MATCH`,
  `RULE_MATCH`, `PREREQUISITE_FAILED`, `ERROR`). A rule match adds
  `ruleIndex` and `ruleId`, an id that survives reordering. `inExperiment`
  marks an evaluation counted in an experiment ([LD-reasons]).
- **OpenTelemetry.** The Go SDK's `ldotel.TracingHook` adds a span event
  named `feature_flag` to the active span on each evaluation
  ([LD-hook] L140–L185). It carries:
  - `feature_flag.key`
  - `feature_flag.provider.name` (`LaunchDarkly`)
  - `feature_flag.context.id`: the fully qualified context key, always
  - `feature_flag.result.variationIndex`
  - `feature_flag.set.id`: the environment id
  - `feature_flag.result.reason.inExperiment`: only when true
  - `feature_flag.result.value`: only with `WithValue()`

  It carries no rule id, no reason kind, and no flag version. It skips
  building attributes when the span is not recording ([LD-hook] L150–L157).
- **Outcomes from OTel.** LaunchDarkly generates metrics for guarded rollouts
  and experiments from OTel traces sent to its own OTLP endpoint. It
  correlates flag span events with HTTP route spans and exception events. Its
  example collector filter keeps only the `feature_flag` events whose
  `inExperiment` is true ([LD-otel]).

**Left out versus never matched.**

- A LaunchDarkly rollout is a set of weighted variations. Every context a
  rule matches lands in **some** variation; nothing falls through
  ([LD-eval] L391–L426).
- In an experiment, the buckets outside the traffic allocation are
  **untracked**. Their contexts receive the control variation, the reason's
  `inExperiment` is false, and they are excluded from results
  ([LD-traffic], [LD-eval] L412–L425).
- A **guarded rollout** compares the new variation with the original
  ([LD-guarded]). It needs an equal split of traffic between the two at each
  step, and no step may exceed 50% ([LD-guarded-create]). The control is
  thus a randomized share the size of the treatment, not the remainder.

**Phases.**

- Every feature event and summary counter carries the **flag version**
  ([LD-events-code]), so an evaluation is tied to the definition that served
  it. A version changes on any edit, not only on a percentage change.
- Experiments run in **iterations**; a change of traffic allocation starts a
  new one.
  - When allocation grows, new tracked buckets come first from untracked
    ones, so contexts keep their variation.
  - When it shrinks, the removed contexts get the control variation and
    leave the results ([LD-traffic], [LD-reshuffle]).
- The guarded-rollout docs say the sample grows as the rollout reaches more
  contexts. They do not say whether analysis restarts per step
  ([LD-guarded], [LD-guarded-create]).

**Privacy.**

- Any attribute but the context key and kind can be **private**. Server-side
  SDKs never send private attributes; client-side SDKs send them for
  evaluation but not in events ([LD-private]).
- The OTel hook always records the context key; the value is opt-in
  ([LD-hook]).

## 2. Statsig

**What the SDKs record.**

- **Exposure events** go to Statsig ([Statsig-logger] L17–L19, L143–L190):
  - `statsig::gate_exposure`: `gate`, `gateValue`, `ruleID`, `configVersion`,
    and, from the evaluation details, `reason`, `configSyncTime`,
    `initTime`, `serverTime`. Plus the user, a time, and secondary exposures
    (gates the evaluation depended on).
  - `statsig::config_exposure`: `config`, `ruleID`, `rulePassed`.
  - `statsig::layer_exposure`.
- **Datadog forwarding** sends counts, not exposures ([Statsig-datadog]):
  - `statsig.check_gate.count`, tagged `environment`, `name`, `value`, and
    similar counts for configs, experiments, layers, and holdouts.
  - Events for configuration changes.

**Left out versus never matched.**

- The evaluator walks the rules in order and **stops at the first matching
  rule**. It then applies that rule's pass percentage
  ([Statsig-eval] L599–L675; bucketing at L693–L707).
- So a context the rule matched but the percentage left out gets `false`
  with **that rule's `ruleID`**. A context no rule matched gets `default`,
  and a disabled gate gives `disabled`.
- Pulse for gates splits a rule's units into Pass, Fail (compared with
  Pass), and **Fail – not in analysis**: failing units left out to keep the
  comparison balanced ([Statsig-exposures]).

**Phases.**

- The Metric Impact tab picks a rule and, when there are several, a
  **rollout stage** ([Statsig-exposures]).
- For a rule at or below 50% with no rollback, Statsig consolidates the
  stages into **one analysis** ([Statsig-stages]):
  - It takes an equal percentage of the other group by the same hashing.
  - Past 50%, the larger group is sampled at (1−p)/p, to avoid bias from
    when units enrolled.
  - A rollback makes the new step's analysis separate.
  - A resalt restarts the analysis from the resalt date.
- A rule rolled from 0% to 100% in one step has no control. Statsig instead
  offers **Pre-Post** results: metric means before and after, for rollouts
  within 30 days, labelled as correlation ([Statsig-prepost]).
- Exposures carry `configVersion` ([Statsig-logger] L158–L160). Stages
  themselves are known from the console's history, not from the records.

**Privacy.** `privateAttributes` are used for targeting and stripped from the
logged user ([Statsig-types] L6–L26, [Statsig-logger] L110, L118). The
Datadog counts list no user identifier ([Statsig-datadog]).

## 3. Unleash

**What the SDKs record.**

- **Usage metrics** to Unleash: a bucket (`start`, `stop`) holding, per flag,
  `yes` and `no` counts and per-variant counts ([Unleash-bucket] L5–L15,
  [Unleash-metrics] L20–L51).
- **Impact metrics**: counters, gauges, and histograms the application
  defines through the SDK ([Unleash-impact]).
  - The SDK labels them `appName`, `environment`, and `origin`; no flag label
    is documented.
  - They are available on Unleash Cloud and in some SDKs. External Prometheus
    data is queried, not ingested.
- **Impression events**, opt-in per flag, are emitted **locally** for the
  application to forward ([Unleash-impressions], [Unleash-impression-code]
  L14–L30). They carry `eventType`, `eventId`, the full `context`,
  `enabled`, `featureName`, and `variant`.

**Left out versus never matched.**

- Strategies are ORed: a flag is on if any strategy resolves true
  ([Unleash-strategies]). A gradual rollout that leaves a context out
  contributes false, like a strategy whose constraints failed.
- Neither the counts nor the impression event names the strategy, so a
  left-out context cannot be told from one never matched: both count as `no`
  or `enabled: false`.

**Phases.**

- **Release plans** apply a template of **milestones**, each with its own
  strategies, to one flag in one environment ([Unleash-templates]).
- Milestones advance by hand, or automatically after a set interval.
  **Safeguards** watch an impact-metric threshold and either pause the
  automation or disable the environment ([Unleash-release]).
- The docs describe thresholds on aggregate series, not a comparison of
  cohorts, and nothing on a record names the milestone ([Unleash-impact],
  [Unleash-release]).

**Privacy.** Flags are evaluated locally in the SDK or Unleash Edge, so no
user data reaches the Unleash instance ([Unleash-privacy]). The context
leaves the process only if the application forwards impression events.

## 4. GrowthBook

**What the SDKs record.**

- **Nothing to GrowthBook.** The application supplies `trackingCallback(experiment,
  result, user)`, called when a context is put into an experiment
  ([GB-js]).
  - The docs' example sends "Experiment Viewed" with the experiment key and
    variation key.
  - The `result` carries `variationId`, `key`, `bucket`, `inExperiment`,
    `hashAttribute`, `hashValue` (the context's identifier), `featureId`,
    and `stickyBucketUsed` ([GB-types] L216–L232).
- `onFeatureUsage(key, result)` gives the feature result: `value`, `source`
  (`defaultValue`, `force`, `experiment`, `override`, …), and `ruleId`
  ([GB-types] L126–L143, [GB-js]).

**Left out versus never matched.**

- A **percentage rollout rule** (a forced value with `coverage`) skips a
  context outside its coverage, and evaluation **continues to the next
  rule**, as in realm. It fires no tracking ([GB-core] L313–L368).
- An **experiment rule** treats a context outside coverage the same way:
  `inExperiment` is false, it falls through, and it is not tracked
  ([GB-core] L412–L427).
- A **safe rollout** is sent to SDKs as an experiment rule ([GB-backend]
  L1837–L1887). Its coverage is the current step's percentage, and its two
  variations (control = the existing value, and the new value) are weighted
  50/50.
  - The docs: each monitored step splits its traffic 50/50 between Rollout
    and Control, so monitored steps top out at 50%. The default steps are
    1%, 5%, 10%, 25%, 50%, then 100% ([GB-safe]).
  - The control is a tracked, randomized group served the old value.
    Contexts outside coverage are not recorded at all.

**Phases.**

- Experiments have explicit **phases** ([GB-changes]). Changing the split,
  adding targeting, or lowering coverage starts a new phase, and results
  restart ("old data" is hidden). Raising coverage or removing a condition is
  done in place.
- The SDK payload carries the latest phase's index as the rule's `phase`
  ([GB-backend] L1480), which reaches `trackingCallback` on the experiment
  ([GB-types] L156–L189).
- Safe rollouts are always phase `0` ([GB-backend] L1884); their steps only
  change coverage.

**Privacy.** GrowthBook is warehouse-native ([GB-js]):

- The application's own callback decides what leaves.
- Auto-attributes are not sent to GrowthBook's servers.
- **Secure attributes** are compared as SHA-256 hashes with the
  organization's salt.
- **Remote evaluation** keeps rules off the client.

## 5. Flagsmith

**What the SDKs record.**

- **Flag analytics**: the SDK counts evaluations per feature name and posts
  `{feature_name: count}` to `/analytics/flags/` about every 10 seconds
  ([FS-analytics] L21–L24, L94–L96).
- **Experiments** (in the Python SDK since 5.4.0, 2026-06-01
  [FS-releases]) record a `$flag_exposure` event to Flagsmith's events API
  ([FS-analytics] L26–L28, L202–L270; [FS-client] L355–L406;
  [FS-experiments]).
  - It carries `feature_name`, `identifier`, `value` (the variant key),
    `traits`, `metadata` (`experiment_id`, `sdk_version`), and a
    `timestamp`.
  - It is sent only when the identity is enrolled in a running experiment
    and has a variant.
- **The engine** labels each flag with a reason ([FS-engine] L215–L232,
  L253–L263, L405–L424): `TARGETING_MATCH; segment=<name>`,
  `SPLIT; weight=<n>`, `DEFAULT` (the feature has targeting, none matched),
  or `STATIC`. The SDK's `Flag` exposes `reason` and `variant`
  ([FS-models]), but neither the analytics counts nor the exposure carries
  the reason.

**Left out versus never matched.**

- A percentage split is a **segment condition** (`PERCENTAGE_SPLIT`)
  ([FS-engine] L500–L512). A context outside it is not in the segment. It
  gets the next segment override or the environment default, reported as
  `DEFAULT`, the same as a context the segment never matched.
- In experiments, identities outside the rollout are not enrolled and record
  no exposure ([FS-experiments]).

**Phases.**

- Nothing on a record identifies a phase. While an experiment runs its flag
  is locked; changing the rollout mid-experiment is warned against
  ([FS-experiments]).
- The Datadog integration forwards **flag change events**, tagged with the
  environment ([FS-datadog]).

**Privacy.** The analytics counts carry no identity ([FS-analytics]).
Exposures carry the identifier and traits, because they are joined to
conversions per identity ([FS-experiments]). Analytics integrations such as
Amplitude receive an identity's full flag states on each identity-flags call
([FS-amplitude]).

## 6. Flipt

**What is recorded.** On the **server** (v2):

- A span event named `flipt.flag_evaluation` ([Flipt-attrs] L8–L37,
  [Flipt-eval] L30–L55, L318–L332) carrying:
  - `flipt.environment`, `flipt.namespace`, `flipt.key`, `flipt.type`
  - `flipt.context.entity_id` and `flipt.context.request_id`, when set
  - `flipt.result.match`
  - `flipt.result.reason`: `match`, `default`, `disabled`, or `unknown`
  - `flipt.result.variant`: the variant key, or the boolean
  - `flipt.result.segments`
- A counter, `flipt_evaluations_results_total`, with `flipt_flag`,
  `flipt_flag_type`, `flipt_match`, `flipt_reason`, `flipt_segments`,
  `flipt_value`, `flipt_namespace`, and `flipt_environment`
  ([Flipt-metrics] L40–L66, [Flipt-eval] L360–L376).

The **client SDKs** evaluate locally and record nothing. They offer
`Before` / `After` hooks with `FlagKey`, `FlagType`, `Value`, `Reason`, and
`SegmentKeys` ([Flipt-client] L111–L131).

**Left out versus never matched.** A boolean flag's ordered rollouts include
**threshold** rollouts, which hash the entity id with the flag key
([Flipt-eval] L400–L465). An entity outside the percentage **falls through**
to the next rollout. If none applies, it gets the flag's default, with reason
`default`. Nothing records which rollout left it out, so it reads the same as
an entity no rollout matched.

**Phases.** Records carry no version or revision ([Flipt-eval]).

**Privacy.** The counter carries no entity id. The span event carries the
entity id whenever the request has one, with no option to leave it out found
in the code ([Flipt-eval] L30–L55).

## 7. ConfigCat

**What is recorded.**

- **Nothing.** SDKs offer `OnFlagEvaluated` ([CC-client] L19–L20) with
  `Key`, `VariationID`, `User`, `IsDefaultValue`, `Error`, `FetchTime`,
  `MatchedTargetingRule`, and `MatchedPercentageOption` ([CC-details]
  L7–L17).
- The Amplitude guide has the application send `$exposure` with `flag_key`,
  `variant`, and an optional `variation_id`. For lengthy text values it sends
  the variation id as `variant` ([CC-amplitude]).
- ConfigCat itself sends **change** records:
  - Datadog events tagged `product_name`, `config_name`, `environment_name`
    ([CC-datadog])
  - Amplitude chart annotations ([CC-amplitude])

**Left out versus never matched.**

- **Percentage options** split 100% among served values, at the top level or
  under a targeting rule ([CC-percentage]).
- Every context that reaches them gets an option. A rule is skipped only when
  the percentage attribute is missing ([CC-evaluation]).
- So there is no left-out set: the comparison is between options, which the
  hook names (`MatchedPercentageOption`).

**Phases.** Nothing on a record; `FetchTime` says when the config was
fetched ([CC-details]). The change annotations mark edits in the tools.

**Privacy.** Evaluation happens in the SDK. ConfigCat does not receive the
user object's attributes ([CC-user]). Variation ids are hashes of values
([CC-amplitude]).

## 8. PostHog

**What the SDKs record.**

- `$feature_flag_called` events go to PostHog, deduplicated per context,
  flag, and outcome ([PH-tracker-spec] L1–L41). The properties
  ([PH-client] L483–L533):
  - `$feature_flag`, `$feature_flag_response`
  - `$feature_flag_id`, `$feature_flag_version`
  - `$feature_flag_reason`, `$feature_flag_request_id`,
    `$feature_flag_evaluated_at`, `$feature_flag_error`
  - `locally_evaluated`, `$feature_flag_has_experiment`
- The **new rule format** ("config version 2"; posthog-python 7.87.0,
  2026-11-11 [PH-changelog]) adds ([PH-tracker-spec] L595–L625):
  - `$feature_flag_config_version`
  - `$feature_flag_reason_code`, which replaces the human-readable reason
  - `$feature_flag_rule_id` (a UUID) and `$feature_flag_rule_type`
    (`targeted_release`, `percentage_rollout`, `experiment`)
  - `$feature_flag_variant_key`
  - a separate `$experiment_exposure` event, only for experiment splits
    ([PH-exposure-spec] L1–L40)
- Application events can carry `$feature/<key>` and `$active_feature_flags`
  ([PH-flag-code]).

**Left out versus never matched.**

- **Original format.** Reasons include `condition_match`,
  `out_of_rollout_bound` (conditions matched, outside the rollout
  percentage), and `no_condition_match` ([PH-engine] L541–L556). When
  several conditions are checked, the most informative reason wins.
- **New format.** Each rule sets `on_rollout_miss` ([PH-engine] L64,
  L72–L78):
  - `return_default` returns the default and **reports the missed rule**:
    reason code `rollout_miss`, with the rule's id and type
    ([PH-tracker-spec] L609–L619).
  - `continue` moves on to the next rule, and **the missed rule is not
    reported**.
- No rollout miss ever sends `$experiment_exposure` ([PH-exposure-spec]).

**Phases.**

- `$feature_flag_version` is on every event. It is the version of the flag's
  row, which each save bumps. `$feature_flag_config_version` is the rule
  format, not a phase ([PH-tracker-spec] L607, [PH-engine] L7).
- Experiments count metric events only after a user's first exposure
  ([PH-exposures]).

**Privacy.** PostHog is itself the analytics store. A server-controlled
"minimal event" mode strips application and super properties from
`$feature_flag_called` for flags with no experiment, keeping an allowlist
([PH-client] L483–L550, [PH-tracker-spec] L255–L279).

## 9. The standards, briefly

[#275](https://github.com/steviebps/realm/issues/275)'s findings cover these in
depth. What bears on this ticket:

- OpenTelemetry's `feature_flag.evaluation` event (Release Candidate)
  recommends `feature_flag.version`, "the version of the ruleset used during
  the evaluation" ([OTel-registry], [OTel-events]).
- Its reasons include `split` (pseudorandom assignment) and
  `targeting_match`.
- It has no attribute for the rule that served a value, and none for a
  rollout that left a context out.
- OpenFeature's Go hooks add a span event and a `feature_flag.evaluation_success_total`
  counter by key, provider, and variant. Flag metadata can add dimensions
  to that counter (`WithFlagMetadataDimensions`), which is the one standard
  path for a rule id ([OF-go-traces], [OF-go-metrics]).

## 10. What this means for realm's tickets

Analysis, not decisions.

- **[#280](https://github.com/steviebps/realm/issues/280) (naming a left-out
  context): nobody records a fall-through miss.**
  - Statsig and PostHog record "matched but left out" only when the rule
    that left the context out also serves it.
  - PostHog's newer format makes this an explicit choice per rule, and its
    `continue` mode (realm's semantics) **drops the missed rule**.
  - Unleash, Flagsmith, Flipt, and GrowthBook's rollout rule fall through as
    realm does, and record nothing.
  - So realm has no precedent to copy for a context left out by one rule and
    served by a later one, or left out by several. It needs its own design:
    for example, a record names both the rule that left the context out and
    the rule that served it.
- **#280 and the baseline: platforms balance the control.**
  - Statsig, LaunchDarkly's guarded rollouts, and GrowthBook's safe rollouts
    all compare equal-sized groups, so a monitored step tops out at 50%.
    Statsig samples the larger group above 50% to avoid bias from when units
    enrolled.
  - The map's baseline (everyone the rule matched but the rollout left out)
    is larger than the cohort below 50%.
  - A monitoring tool comparing rates can cope with unequal sizes. It cannot
    remove enrollment-time bias unless a record lets it pick a comparable
    slice, such as the context's bucket, or a marker for a control slice of
    the cohort's size.
- **[#281](https://github.com/steviebps/realm/issues/281) (telling phases
  apart): no platform puts the percentage on its records.**
  - The precedents are a flag version on every record (LaunchDarkly,
    PostHog; Statsig's `configVersion`; OpenTelemetry's
    `feature_flag.version`), an explicit phase id (GrowthBook experiments),
    or the vendor's own change history (Statsig's stages).
  - A version changes on every edit to the flag, and realm's revision on
    every write to the chamber. Neither alone says which change was a
    rollout step.
  - The vendors that rely on versions also keep the change history on their
    own servers, which realm's "no change markers" decision rules out for
    the monitoring tool.
  - So a record that must identify the phase by itself points toward
    carrying the percentage, or an id that changes only at a rollout step.
  - Also, Statsig pools steps that only grew, and GrowthBook raises coverage
    in place. Both treat a growing rollout as one analysis unless it shrank,
    was re-split, or was rolled back. Whether a "phase" (per the glossary,
    per percentage) is the right analysis unit, or only a label, may be
    worth settling in #281.
- **[#279](https://github.com/steviebps/realm/issues/279) (the record's fields
  and opt-ins).**
  - LaunchDarkly's OTel hook and Flipt's server span send the context key by
    default, and OpenTelemetry recommends `feature_flag.context.id`.
  - realm's decision (no context key unless the install opts in) is stricter
    than those, and in line with Unleash, ConfigCat, and Flipt's counter.
  - Platforms that build a cohort comparison in their own store
    (LaunchDarkly, Statsig, GrowthBook, PostHog, Flagsmith) all need the
    identifier, because they join outcomes to exposures per unit.
  - realm's model, where a monitoring tool splits request-level outcomes by
    an attribute on the same span or request, is closest to LaunchDarkly's
    OTel route: flag span events plus HTTP route spans and exceptions. That
    route needs no identifier.
- **[#283](https://github.com/steviebps/realm/issues/283) (telling the caller
  what served a value).** LaunchDarkly (reason with `ruleId` and
  `inExperiment`), GrowthBook (`source`, `ruleId`), ConfigCat (matched rule
  and percentage option), Flagsmith (`reason`, `variant`), and Flipt
  (`Reason`, `SegmentKeys`) all hand this to the caller or a hook. That is
  how the delivery-only platforms let an application label its own outcome
  metrics.

## 11. Sources

All documentation pages were accessed on 2026-12-14 and show no date of their
own. Code is cited at a commit, with the commit's date.

| Id | Source | Date |
|---|---|---|
| LD-events-code | [launchdarkly/go-sdk-events `events_output.go`](https://github.com/launchdarkly/go-sdk-events/blob/ae148cf58c657bb20f6ea08834aeb1c4d76530b1/events_output.go) | 2026-09-24 |
| LD-events-doc | [LaunchDarkly: Analytics events](https://launchdarkly.com/docs/sdk/concepts/events) | accessed 2026-12-14 |
| LD-reasons | [LaunchDarkly: Evaluation reasons](https://launchdarkly.com/docs/sdk/concepts/evaluation-reasons) | accessed 2026-12-14 |
| LD-hook | [launchdarkly/go-server-sdk `ldotel/tracing_hook.go`](https://github.com/launchdarkly/go-server-sdk/blob/da070cc803c705749b412d347cae2827834abd9c/ldotel/tracing_hook.go) | 2026-07-28 |
| LD-otel | [LaunchDarkly: OpenTelemetry in server-side SDKs](https://launchdarkly.com/docs/sdk/features/opentelemetry-server-side) | accessed 2026-12-14 |
| LD-eval | [launchdarkly/go-server-sdk-evaluation `evaluator.go`](https://github.com/launchdarkly/go-server-sdk-evaluation/blob/e71a6c1e005590c1492aa31daba499b95d2e75a9/evaluator.go) | 2026-12-14 |
| LD-traffic | [LaunchDarkly: Experiment traffic assignment](https://launchdarkly.com/docs/home/experimentation/traffic-assignment) | accessed 2026-12-14 |
| LD-reshuffle | [LaunchDarkly: Traffic reshuffling](https://launchdarkly.com/docs/home/experimentation/reshuffle) | accessed 2026-12-14 |
| LD-guarded | [LaunchDarkly: Guarded rollouts](https://launchdarkly.com/docs/home/releases/guarded-rollouts) | accessed 2026-12-14 |
| LD-guarded-create | [LaunchDarkly: Creating guarded rollouts](https://launchdarkly.com/docs/home/releases/creating-guarded-rollouts) | accessed 2026-12-14 |
| LD-private | [LaunchDarkly: Private attributes](https://launchdarkly.com/docs/sdk/features/private-attributes) | accessed 2026-12-14 |
| Statsig-logger | [statsig-io/go-sdk `logger.go`](https://github.com/statsig-io/go-sdk/blob/fd6cb5227bcf38152c59b0604dbf5a57ac9fc1d8/logger.go) | 2026-03-12 |
| Statsig-eval | [statsig-io/go-sdk `evaluator.go`](https://github.com/statsig-io/go-sdk/blob/e801155f92ee4fb072557d9700123b08dcce10e3/evaluator.go) | 2025-12-23 |
| Statsig-types | [statsig-io/go-sdk `types.go`](https://github.com/statsig-io/go-sdk/blob/1de35626d00939e6f8e152a3f31e5224d45ea1e3/types.go) | 2025-07-28 |
| Statsig-exposures | [Statsig: Viewing Feature Gate exposures](https://docs.statsig.com/feature-flags/view-exposures) | accessed 2026-12-14 |
| Statsig-stages | [Statsig: Multiple rollout stages](https://docs.statsig.com/feature-flags/multiple-rollout-stages) | accessed 2026-12-14 |
| Statsig-prepost | [Statsig: Pre-Post results](https://docs.statsig.com/feature-flags/pre-post-results) | accessed 2026-12-14 |
| Statsig-datadog | [Statsig: Datadog integration](https://docs.statsig.com/integrations/datadog) | accessed 2026-12-14 |
| Unleash-bucket | [Unleash/unleash-go-sdk `internal/api/metrics.go`](https://github.com/Unleash/unleash-go-sdk/blob/a926f7d04ff3b0eaf73902e4e71a03151cf672dd/internal/api/metrics.go) | 2022-02-28 |
| Unleash-metrics | [Unleash/unleash-go-sdk `metrics.go`](https://github.com/Unleash/unleash-go-sdk/blob/d095a7aafbf41d3b37ce7d70487abe28373288da/metrics.go) | 2026-07-06 |
| Unleash-impression-code | [Unleash/unleash-go-sdk `impression.go`](https://github.com/Unleash/unleash-go-sdk/blob/c41c987fdebeca2d4e56395836863fe15cdee128/impression.go) | 2025-12-04 |
| Unleash-impressions | [Unleash: Impression data](https://docs.getunleash.io/reference/impression-data) | accessed 2026-12-14 |
| Unleash-impact | [Unleash: Impact metrics](https://docs.getunleash.io/reference/impact-metrics) | accessed 2026-12-14 |
| Unleash-templates | [Unleash: Release templates](https://docs.getunleash.io/reference/release-templates) | accessed 2026-12-14 |
| Unleash-release | [Unleash: Release management overview](https://docs.getunleash.io/concepts/release-management-overview) | accessed 2026-12-14 |
| Unleash-strategies | [Unleash: Activation strategies](https://docs.getunleash.io/reference/activation-strategies) | accessed 2026-12-14 |
| Unleash-privacy | [Unleash: Data privacy](https://docs.getunleash.io/privacy-and-compliance/data-privacy) | accessed 2026-12-14 |
| GB-core | [growthbook/growthbook `packages/sdk-js/src/core.ts`](https://github.com/growthbook/growthbook/blob/4391ea1dbba069cff353220d761b1b69e41b5ac0/packages/sdk-js/src/core.ts) | 2026-11-18 |
| GB-types | [growthbook/growthbook `packages/sdk-js/src/types/growthbook.ts`](https://github.com/growthbook/growthbook/blob/977ba92c4ad127152a5432664cb7b77a3049c457/packages/sdk-js/src/types/growthbook.ts) | 2026-11-30 |
| GB-backend | [growthbook/growthbook `packages/back-end/src/util/features.ts`](https://github.com/growthbook/growthbook/blob/977ba92c4ad127152a5432664cb7b77a3049c457/packages/back-end/src/util/features.ts) | 2026-11-30 |
| GB-js | [GrowthBook: JavaScript SDK](https://docs.growthbook.io/lib/js) | accessed 2026-12-14 |
| GB-safe | [GrowthBook: Safe rollouts](https://docs.growthbook.io/features/safe-rollouts) | accessed 2026-12-14 |
| GB-changes | [GrowthBook: Making experiment changes](https://docs.growthbook.io/app/making-experiment-changes) | accessed 2026-12-14 |
| FS-analytics | [Flagsmith/flagsmith-python-client `flagsmith/analytics.py`](https://github.com/Flagsmith/flagsmith-python-client/blob/14a8f5e281ec4c847b72f80917ca4f23a52441c0/flagsmith/analytics.py) | 2026-11-16 |
| FS-client | [Flagsmith/flagsmith-python-client `flagsmith/flagsmith.py`](https://github.com/Flagsmith/flagsmith-python-client/blob/14a8f5e281ec4c847b72f80917ca4f23a52441c0/flagsmith/flagsmith.py) | 2026-11-16 |
| FS-releases | [Flagsmith/flagsmith-python-client release v5.4.0](https://github.com/Flagsmith/flagsmith-python-client/releases/tag/v5.4.0) (experimentation surface) | 2026-06-01 |
| FS-models | [Flagsmith/flagsmith-python-client `flagsmith/models.py`](https://github.com/Flagsmith/flagsmith-python-client/blob/4a25d5071114c6e5e50b7e848f615bf7d8f730f5/flagsmith/models.py) | 2026-11-06 |
| FS-engine | [Flagsmith/flagsmith-engine `flag_engine/segments/evaluator.py`](https://github.com/Flagsmith/flagsmith-engine/blob/534cc9956f91920e8b1c659d0c9e802ac2922119/flag_engine/segments/evaluator.py) | 2026-10-08 |
| FS-experiments | [Flagsmith: Run an experiment](https://docs.flagsmith.com/experimentation/run-an-experiment) | accessed 2026-12-14 |
| FS-datadog | [Flagsmith: Datadog integration](https://docs.flagsmith.com/integrations/datadog) | accessed 2026-12-14 |
| FS-amplitude | [Flagsmith: Amplitude integration](https://docs.flagsmith.com/integrations/analytics/amplitude) | accessed 2026-12-14 |
| Flipt-attrs | [flipt-io/flipt (v2) `internal/server/tracing/attributes.go`](https://github.com/flipt-io/flipt/blob/c6fe6487fa8e9071fa6bc4dd41f7425933521404/internal/server/tracing/attributes.go) | 2025-10-01 |
| Flipt-metrics | [flipt-io/flipt (v2) `internal/server/metrics/metrics.go`](https://github.com/flipt-io/flipt/blob/9e5024af29543d2f56192c0a989e790d3185bb92/internal/server/metrics/metrics.go) | 2025-05-13 |
| Flipt-eval | [flipt-io/flipt (v2) `internal/server/evaluation/evaluation.go`](https://github.com/flipt-io/flipt/blob/1c1660cc4fd0dbe62f128e2e499318ca7ddef5ac/internal/server/evaluation/evaluation.go) | 2026-10-22 |
| Flipt-client | [flipt-io/flipt-client-sdks `flipt-client-go/types.go`](https://github.com/flipt-io/flipt-client-sdks/blob/69d6018fa5dff072818577cdcdb844d59741ff15/flipt-client-go/types.go) | 2025-10-09 |
| CC-details | [configcat/go-sdk `eval_details.go`](https://github.com/configcat/go-sdk/blob/fced3cb070d5f00d69a28bf576ffab66ec9c8698/eval_details.go) | 2023-12-07 |
| CC-client | [configcat/go-sdk `configcat_client.go`](https://github.com/configcat/go-sdk/blob/e75bfe2ac055f7617cc576383a618e3fcc44c447/configcat_client.go) | 2025-10-22 |
| CC-percentage | [ConfigCat: Percentage options](https://configcat.com/docs/targeting/percentage-options/) | accessed 2026-12-14 |
| CC-evaluation | [ConfigCat: Feature flag evaluation](https://configcat.com/docs/targeting/feature-flag-evaluation/) | accessed 2026-12-14 |
| CC-user | [ConfigCat: User object](https://configcat.com/docs/targeting/user-object/) | accessed 2026-12-14 |
| CC-datadog | [ConfigCat: Datadog integration](https://configcat.com/docs/integrations/datadog/) | accessed 2026-12-14 |
| CC-amplitude | [ConfigCat: Amplitude integration](https://configcat.com/docs/integrations/amplitude/) | accessed 2026-12-14 |
| PH-client | [PostHog/posthog-python `posthog/client.py`](https://github.com/PostHog/posthog-python/blob/a29075ad5f68e34424fcce87f73612fbf7d9ab3e/posthog/client.py) | 2026-12-14 |
| PH-changelog | [PostHog/posthog-python `posthog/CHANGELOG.md`, 7.87.0](https://github.com/PostHog/posthog-python/blob/91aee69891076f6cd098dd9fe5c3dee8e94e7cd4/posthog/CHANGELOG.md) | 7.87.0: 2026-11-11 |
| PH-tracker-spec | [PostHog/sdk-specs `feature-flag-called-tracker/spec.md`](https://github.com/PostHog/sdk-specs/blob/a1c38b6499d51a4cdcd0171d2ee11d69fbd2a556/openspec/specs/feature-flag-called-tracker/spec.md) | 2026-12-02 |
| PH-exposure-spec | [PostHog/sdk-specs `experiment-exposure/spec.md`](https://github.com/PostHog/sdk-specs/blob/47973ae25c1cb3319fed40520c12f66001de3106/openspec/specs/experiment-exposure/spec.md) | 2026-11-10 |
| PH-engine | [PostHog/posthog `docs/internal/feature-flags/flag-evaluation-engine.md`](https://github.com/PostHog/posthog/blob/8328c9920615d7fde2fd9dd46c8c74516c33024d/docs/internal/feature-flags/flag-evaluation-engine.md) | 2026-12-01 |
| PH-exposures | [PostHog: Experiment exposures](https://posthog.com/docs/experiments/exposures) | accessed 2026-12-14 |
| PH-flag-code | [PostHog: Adding feature flag code](https://posthog.com/docs/feature-flags/adding-feature-flag-code) | accessed 2026-12-14 |
| OTel-registry | [open-telemetry/semantic-conventions `model/feature-flags/registry.yaml`](https://github.com/open-telemetry/semantic-conventions/blob/2f5141f21a627f43d8efaf92aa5d9b89d010dce7/model/feature-flags/registry.yaml) | 2026-02-15 |
| OTel-events | [open-telemetry/semantic-conventions `model/feature-flags/events.yaml`](https://github.com/open-telemetry/semantic-conventions/blob/c63d375f9d4b0ea4a115566138617a29c7416ae5/model/feature-flags/events.yaml) | 2026-07-21 |
| OF-go-traces | [open-feature/go-sdk-contrib `hooks/open-telemetry/pkg/traces.go`](https://github.com/open-feature/go-sdk-contrib/blob/dbd6cb51e0adad756b8ad20c9f2da1cce823f72a/hooks/open-telemetry/pkg/traces.go) | 2025-11-24 |
| OF-go-metrics | [open-feature/go-sdk-contrib `hooks/open-telemetry/pkg/metrics.go`](https://github.com/open-feature/go-sdk-contrib/blob/4d0a91cf71db9c751240bfa476b4fab226b7e909/hooks/open-telemetry/pkg/metrics.go) | 2025-06-25 |

[LD-events-code]: https://github.com/launchdarkly/go-sdk-events/blob/ae148cf58c657bb20f6ea08834aeb1c4d76530b1/events_output.go
[LD-events-doc]: https://launchdarkly.com/docs/sdk/concepts/events
[LD-reasons]: https://launchdarkly.com/docs/sdk/concepts/evaluation-reasons
[LD-hook]: https://github.com/launchdarkly/go-server-sdk/blob/da070cc803c705749b412d347cae2827834abd9c/ldotel/tracing_hook.go#L140-L185
[LD-otel]: https://launchdarkly.com/docs/sdk/features/opentelemetry-server-side
[LD-eval]: https://github.com/launchdarkly/go-server-sdk-evaluation/blob/e71a6c1e005590c1492aa31daba499b95d2e75a9/evaluator.go#L391-L426
[LD-traffic]: https://launchdarkly.com/docs/home/experimentation/traffic-assignment
[LD-reshuffle]: https://launchdarkly.com/docs/home/experimentation/reshuffle
[LD-guarded]: https://launchdarkly.com/docs/home/releases/guarded-rollouts
[LD-guarded-create]: https://launchdarkly.com/docs/home/releases/creating-guarded-rollouts
[LD-private]: https://launchdarkly.com/docs/sdk/features/private-attributes
[Statsig-logger]: https://github.com/statsig-io/go-sdk/blob/fd6cb5227bcf38152c59b0604dbf5a57ac9fc1d8/logger.go#L143-L190
[Statsig-eval]: https://github.com/statsig-io/go-sdk/blob/e801155f92ee4fb072557d9700123b08dcce10e3/evaluator.go#L599-L675
[Statsig-types]: https://github.com/statsig-io/go-sdk/blob/1de35626d00939e6f8e152a3f31e5224d45ea1e3/types.go#L6-L26
[Statsig-exposures]: https://docs.statsig.com/feature-flags/view-exposures
[Statsig-stages]: https://docs.statsig.com/feature-flags/multiple-rollout-stages
[Statsig-prepost]: https://docs.statsig.com/feature-flags/pre-post-results
[Statsig-datadog]: https://docs.statsig.com/integrations/datadog
[Unleash-bucket]: https://github.com/Unleash/unleash-go-sdk/blob/a926f7d04ff3b0eaf73902e4e71a03151cf672dd/internal/api/metrics.go#L5-L15
[Unleash-metrics]: https://github.com/Unleash/unleash-go-sdk/blob/d095a7aafbf41d3b37ce7d70487abe28373288da/metrics.go#L20-L51
[Unleash-impression-code]: https://github.com/Unleash/unleash-go-sdk/blob/c41c987fdebeca2d4e56395836863fe15cdee128/impression.go#L14-L30
[Unleash-impressions]: https://docs.getunleash.io/reference/impression-data
[Unleash-impact]: https://docs.getunleash.io/reference/impact-metrics
[Unleash-templates]: https://docs.getunleash.io/reference/release-templates
[Unleash-release]: https://docs.getunleash.io/concepts/release-management-overview
[Unleash-strategies]: https://docs.getunleash.io/reference/activation-strategies
[Unleash-privacy]: https://docs.getunleash.io/privacy-and-compliance/data-privacy
[GB-core]: https://github.com/growthbook/growthbook/blob/4391ea1dbba069cff353220d761b1b69e41b5ac0/packages/sdk-js/src/core.ts#L313-L427
[GB-types]: https://github.com/growthbook/growthbook/blob/977ba92c4ad127152a5432664cb7b77a3049c457/packages/sdk-js/src/types/growthbook.ts#L126-L232
[GB-backend]: https://github.com/growthbook/growthbook/blob/977ba92c4ad127152a5432664cb7b77a3049c457/packages/back-end/src/util/features.ts#L1837-L1887
[GB-js]: https://docs.growthbook.io/lib/js
[GB-safe]: https://docs.growthbook.io/features/safe-rollouts
[GB-changes]: https://docs.growthbook.io/app/making-experiment-changes
[FS-analytics]: https://github.com/Flagsmith/flagsmith-python-client/blob/14a8f5e281ec4c847b72f80917ca4f23a52441c0/flagsmith/analytics.py
[FS-client]: https://github.com/Flagsmith/flagsmith-python-client/blob/14a8f5e281ec4c847b72f80917ca4f23a52441c0/flagsmith/flagsmith.py#L355-L406
[FS-releases]: https://github.com/Flagsmith/flagsmith-python-client/releases/tag/v5.4.0
[FS-models]: https://github.com/Flagsmith/flagsmith-python-client/blob/4a25d5071114c6e5e50b7e848f615bf7d8f730f5/flagsmith/models.py
[FS-engine]: https://github.com/Flagsmith/flagsmith-engine/blob/534cc9956f91920e8b1c659d0c9e802ac2922119/flag_engine/segments/evaluator.py
[FS-experiments]: https://docs.flagsmith.com/experimentation/run-an-experiment
[FS-datadog]: https://docs.flagsmith.com/integrations/datadog
[FS-amplitude]: https://docs.flagsmith.com/integrations/analytics/amplitude
[Flipt-attrs]: https://github.com/flipt-io/flipt/blob/c6fe6487fa8e9071fa6bc4dd41f7425933521404/internal/server/tracing/attributes.go#L8-L37
[Flipt-metrics]: https://github.com/flipt-io/flipt/blob/9e5024af29543d2f56192c0a989e790d3185bb92/internal/server/metrics/metrics.go#L40-L66
[Flipt-eval]: https://github.com/flipt-io/flipt/blob/1c1660cc4fd0dbe62f128e2e499318ca7ddef5ac/internal/server/evaluation/evaluation.go
[Flipt-client]: https://github.com/flipt-io/flipt-client-sdks/blob/69d6018fa5dff072818577cdcdb844d59741ff15/flipt-client-go/types.go#L111-L131
[CC-details]: https://github.com/configcat/go-sdk/blob/fced3cb070d5f00d69a28bf576ffab66ec9c8698/eval_details.go#L7-L17
[CC-client]: https://github.com/configcat/go-sdk/blob/e75bfe2ac055f7617cc576383a618e3fcc44c447/configcat_client.go#L19-L20
[CC-percentage]: https://configcat.com/docs/targeting/percentage-options/
[CC-evaluation]: https://configcat.com/docs/targeting/feature-flag-evaluation/
[CC-user]: https://configcat.com/docs/targeting/user-object/
[CC-datadog]: https://configcat.com/docs/integrations/datadog/
[CC-amplitude]: https://configcat.com/docs/integrations/amplitude/
[PH-client]: https://github.com/PostHog/posthog-python/blob/a29075ad5f68e34424fcce87f73612fbf7d9ab3e/posthog/client.py#L483-L620
[PH-changelog]: https://github.com/PostHog/posthog-python/blob/91aee69891076f6cd098dd9fe5c3dee8e94e7cd4/posthog/CHANGELOG.md
[PH-tracker-spec]: https://github.com/PostHog/sdk-specs/blob/a1c38b6499d51a4cdcd0171d2ee11d69fbd2a556/openspec/specs/feature-flag-called-tracker/spec.md
[PH-exposure-spec]: https://github.com/PostHog/sdk-specs/blob/47973ae25c1cb3319fed40520c12f66001de3106/openspec/specs/experiment-exposure/spec.md
[PH-engine]: https://github.com/PostHog/posthog/blob/8328c9920615d7fde2fd9dd46c8c74516c33024d/docs/internal/feature-flags/flag-evaluation-engine.md
[PH-exposures]: https://posthog.com/docs/experiments/exposures
[PH-flag-code]: https://posthog.com/docs/feature-flags/adding-feature-flag-code
[OTel-registry]: https://github.com/open-telemetry/semantic-conventions/blob/2f5141f21a627f43d8efaf92aa5d9b89d010dce7/model/feature-flags/registry.yaml
[OTel-events]: https://github.com/open-telemetry/semantic-conventions/blob/c63d375f9d4b0ea4a115566138617a29c7416ae5/model/feature-flags/events.yaml
[OF-go-traces]: https://github.com/open-feature/go-sdk-contrib/blob/dbd6cb51e0adad756b8ad20c9f2da1cce823f72a/hooks/open-telemetry/pkg/traces.go
[OF-go-metrics]: https://github.com/open-feature/go-sdk-contrib/blob/4d0a91cf71db9c751240bfa476b4fab226b7e909/hooks/open-telemetry/pkg/metrics.go
