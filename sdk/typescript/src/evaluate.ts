// A port of realm's evaluation (pkg/targeting.go and pkg/flag.go). It must
// produce exactly what the Go SDK and server do; sdk/conformance/evaluation.json
// holds the cases both run.

import { canonical, compareParsed, parse, type Parsed } from './semver.js';
import { sha1Words } from './sha1.js';
import { RealmError } from './transport.js';
import type {
  Chamber,
  Clause,
  EvaluatedFlags,
  EvaluationContext,
  Flag,
  FlagType,
  Rollout,
  Schedule,
  TargetingRule,
} from './types.js';
import { checkChamber, isFlagType, isOperator, scheduleBounds } from './validate.js';

/** The attribute name under which `EvaluationContext.key` is exposed. */
export const KEY_ATTRIBUTE = 'key';

/** The attribute the `version` option sets, matched by the semver operators by convention. */
export const VERSION_ATTRIBUTE = 'version';

// The maximum value of the 15 leading hex digits (60 bits) of the bucketing
// hash, 2 ** 60 - 1, as a double holds it: rounded up, as the Go SDK's is.
const LONG_SCALE = 2 ** 60;

// The largest double below 100.
const MAX_BUCKET = 100 - 2 ** -46;

const encoder = new TextEncoder();

/**
 * Returns a stable value in [0, 100) for seed and key: the 60 leading bits of
 * SHA-1("<seed>.<key>"), scaled.
 */
export function bucket(seed: string, key: string): number {
  const [h0, h1] = sha1Words(encoder.encode(`${seed}.${key}`));
  // Both terms are exact; adding them rounds the 60-bit value to the nearest
  // double, exactly as Go's float64(uint64) conversion does.
  return scaleBucket(h0 * 2 ** 28 + (h1 >>> 4));
}

/** Scales the leading 60 bits of a bucketing hash, rounded to a double, to [0, 100). */
export function scaleBucket(val: number): number {
  // The 64 largest 60-bit values round up to 2^60, as LONG_SCALE does, so
  // they would scale to 100: outside even a 100% rollout.
  return Math.min((val / LONG_SCALE) * 100, MAX_BUCKET);
}

/**
 * Returns the named attribute of context, falling back to the process-wide
 * defaults, or undefined when it is absent. `key` resolves to context.key.
 * Values are read as attributeValue reads them, so a number that a
 * JavaScript caller passed matches as its string.
 */
export function attribute(
  context: EvaluationContext,
  defaults: Record<string, string> | undefined,
  name: string,
): string | undefined {
  if (name === KEY_ATTRIBUTE) {
    const key = attributeValue(context.key);
    if (key) return key;
  }
  const attributes = context.attributes;
  if (typeof attributes === 'object' && attributes !== null && Object.hasOwn(attributes, name)) {
    const value = attributeValue(attributes[name]);
    if (value !== undefined) return value;
  }
  if (defaults && Object.hasOwn(defaults, name)) return attributeValue(defaults[name]);
  return undefined;
}

/**
 * Returns value as an attribute value: a string as it is, and a number or
 * boolean (which JavaScript callers pass, but the server does not accept) as
 * a string. Anything else is undefined, so it counts as a missing attribute.
 */
export function attributeValue(value: unknown): string | undefined {
  switch (typeof value) {
    case 'string':
      return value;
    case 'number':
    case 'boolean':
      return String(value);
    default:
      return undefined;
  }
}

/**
 * Returns attributes with every value a string, as attributeValue reads it,
 * leaving out values it cannot read; undefined when attributes is not an
 * object. It returns attributes itself when every value is a string already.
 */
export function stringAttributes(attributes: unknown): Record<string, string> | undefined {
  if (typeof attributes !== 'object' || attributes === null || Array.isArray(attributes)) return undefined;
  const entries = Object.entries(attributes);
  if (entries.every(([, value]) => typeof value === 'string')) return attributes as Record<string, string>;
  const strings: Record<string, string> = {};
  for (const [name, value] of entries) {
    const v = attributeValue(value);
    if (v !== undefined) strings[name] = v;
  }
  return strings;
}

/**
 * Returns context as the server accepts it: its key and attribute values as
 * strings (see attributeValue), leaving out values that cannot be. It returns
 * context itself when that changes nothing, and an empty context for one
 * that is not an object.
 */
export function normalizeContext(context: EvaluationContext | null | undefined): EvaluationContext {
  if (typeof context !== 'object' || context === null) return {};
  const key = context.key === undefined ? undefined : attributeValue(context.key);
  const attributes = context.attributes === undefined ? undefined : stringAttributes(context.attributes);
  if (key === context.key && attributes === context.attributes) return context;
  const normalized: EvaluationContext = {};
  if (key !== undefined) normalized.key = key;
  if (attributes !== undefined) normalized.attributes = attributes;
  return normalized;
}

/** Reports whether the clause holds for context. A missing attribute never matches. */
export function clauseMatches(
  clause: Clause,
  context: EvaluationContext,
  defaults?: Record<string, string>,
): boolean {
  const v = attribute(context, defaults, clause.attribute);
  if (v === undefined) return false;
  switch (clause.op) {
    case 'in':
      return hasValue(clause.values, v);
    case 'notIn':
      return !hasValue(clause.values, v);
    case 'startsWith':
      // a null value is "", as in Go, which every attribute starts with
      return clause.values.some((want) => v.startsWith(want ?? ''));
    case 'semverGte':
    case 'semverLte': {
      const have = parseVersion(v);
      if (!have) return false;
      const cmp = compareParsed(have, semverBound(clause));
      return clause.op === 'semverGte' ? cmp >= 0 : cmp <= 0;
    }
    default:
      return false;
  }
}

// hasValue reports whether values holds v. A null value (which reads
// accept, though the server never writes one) is "", as the Go SDK reads it.
function hasValue(values: readonly (string | null)[], v: string): boolean {
  return values.includes(v) || (v === '' && values.includes(null));
}

// Parsed semver bounds, so evaluation parses each clause's once, as the Go
// SDK parses it when it decodes the clause. Chambers are not mutated once
// received.
const semverBounds = new WeakMap<Clause, Parsed>();

// semverBound returns clause's bound. It throws for one that is not a
// version, which checkChamber refuses before a chamber is evaluated.
function semverBound(clause: Clause): Parsed {
  let bound = semverBounds.get(clause);
  if (bound === undefined) {
    const raw = clause.values[0] ?? '';
    bound = parse(canonical(raw));
    if (!bound) throw new RealmError(`${JSON.stringify(raw)} is not a valid semantic version`);
    semverBounds.set(clause, bound);
  }
  return bound;
}

// The version parseVersion parsed last: usually the process-wide one, which
// the Go SDK caches too, so it is not parsed on every evaluation.
let lastVersion: { raw: string; parsed: Parsed | undefined } | undefined;

function parseVersion(v: string): Parsed | undefined {
  if (lastVersion?.raw !== v) lastVersion = { raw: v, parsed: parse(canonical(v)) };
  return lastVersion.parsed;
}

// rolloutIncludes reports whether context falls within the rollout. No
// rollout includes every context; a context missing the bucketing attribute
// is never included.
function rolloutIncludes(
  rollout: Rollout | undefined,
  flagKey: string,
  context: EvaluationContext,
  defaults?: Record<string, string>,
): boolean {
  if (!rollout) return true;
  const v = attribute(context, defaults, rollout.bucketBy || KEY_ATTRIBUTE);
  if (!v) return false;
  return bucket(rollout.seed || flagKey, v) < rollout.percentage;
}

// scheduleIncludes reports whether now (milliseconds since the epoch) falls
// within the schedule: at or after its start and before its end. No schedule
// includes every time.
function scheduleIncludes(schedule: Schedule | undefined, now: number): boolean {
  if (!schedule) return true;
  const [start, end] = scheduleBounds(schedule);
  return now >= start && now < end;
}

/**
 * Returns the index in `flag.targeting` of the first targeting rule that
 * applies, or -1 when none does and the flag serves its default. Paused
 * rules (`pausedTargeting`) never apply. Schedules are evaluated at now,
 * which defaults to the current time.
 */
export function servingRule(
  flagKey: string,
  flag: Flag,
  context: EvaluationContext,
  defaults?: Record<string, string>,
  now: number = Date.now(),
): number {
  return (flag.targeting ?? []).findIndex(
    (rule) =>
      scheduleIncludes(rule.schedule, now) &&
      (rule.clauses ?? []).every((c) => clauseMatches(c, context, defaults)) &&
      rolloutIncludes(rule.rollout, flagKey, context, defaults),
  );
}

/**
 * The first time after now at which a schedule in chamber, one checkChamber
 * accepts, starts or ends, or undefined when none does, as the Go SDK finds
 * it (nextScheduleChange in pkg/chamber.go). Both are milliseconds since the epoch.
 * Paused rules, which are never evaluated, do not count, and neither do the
 * flags of a type this SDK does not know, which checkChamber leaves unchecked.
 */
export function nextScheduleChange(chamber: Chamber, now: number): number | undefined {
  let next = Infinity;
  for (const flag of Object.values(chamber.rules ?? {})) {
    if (!flag || !isFlagType(flag.type)) continue;
    for (const { schedule } of flag.targeting ?? []) {
      if (!schedule) continue;
      for (const bound of scheduleBounds(schedule)) {
        if (bound > now && bound < next) next = bound;
      }
    }
  }
  return next === Infinity ? undefined : next;
}

// ruleAt returns the targeting rule at index (servingRule's), or undefined at
// -1, the flag's default.
function ruleAt(flag: Flag, index: number): TargetingRule | undefined {
  return index < 0 ? undefined : flag.targeting?.[index];
}

/** Returns the value the rule at index (servingRule's) serves: -1 is the flag's default. */
export function ruleValue(flag: Flag, index: number): unknown {
  return (ruleAt(flag, index) ?? flag).value;
}

// The rule name realm.flag.evaluations reports when a flag serves its default.
const DEFAULT_RULE = 'default';

/**
 * Names the targeting rule at index (servingRule's) as realm.flag.evaluations
 * reports it: its id, or its position (`#2`) when it has none; -1 names the
 * default, `default`.
 */
export function ruleName(flag: Flag, index: number): string {
  const rule = ruleAt(flag, index);
  if (!rule) return DEFAULT_RULE;
  return typeof rule.id === 'string' && rule.id !== '' ? rule.id : `#${index + 1}`;
}

/**
 * Resolves every flag in the chamber for context, evaluating every schedule at
 * the same instant, now (the current time by default). A flag of a type this
 * SDK does not know (from a newer server) is left out, as the Go SDK leaves
 * it out; getters return their fallbacks for it. It throws a RealmError for
 * a chamber holding a flag the Go SDK would refuse to read (a rollout
 * percentage above 100, say), as a client refuses one from the server.
 */
export function evaluateChamber(
  chamber: Chamber,
  context: EvaluationContext,
  defaults?: Record<string, string>,
  now: number = Date.now(),
): EvaluatedFlags {
  const flags: EvaluatedFlags = {};
  for (const [key, flag] of Object.entries(checkChamber(chamber).rules ?? {})) {
    if (!flag || !isFlagType(flag.type)) continue;
    flags[key] = { type: flag.type, value: ruleValue(flag, servingRule(key, flag, context, defaults, now)) };
  }
  return flags;
}

/**
 * The keys, sorted, of the flags in chamber this SDK cannot fully evaluate,
 * as the Go SDK finds them (Chamber.unsupportedFlags): a flag of a type it
 * does not know returns the caller's fallback, and a rule with an operator
 * it does not know never matches.
 */
export function unsupportedFlags(chamber: Chamber): string[] {
  const keys: string[] = [];
  for (const [key, flag] of Object.entries(chamber.rules ?? {})) {
    if (!flag) continue;
    // The targeting of an unknown type may have any shape, so it is not read.
    const supported =
      isFlagType(flag.type) &&
      (flag.targeting ?? []).every((rule) => (rule.clauses ?? []).every((clause) => isOperator(clause.op)));
    if (!supported) keys.push(key);
  }
  return keys.sort();
}

/** Reports whether a flag of type, serving value, serves the wanted type. */
export function hasType(type: FlagType | undefined, value: unknown, want: FlagType): boolean {
  return type === want && (want === 'custom' || typeof value === want);
}

/**
 * Returns a deep copy of value, a flag's value, so that a caller that changes
 * the copy does not change what later reads return. Primitives are returned
 * as they are, and so is a value that cannot be copied: one from the server
 * is JSON, which always can, but a bootstrap value might not be.
 */
export function copyValue<T>(value: T): T {
  if (typeof value !== 'object' || value === null) return value;
  try {
    return typeof structuredClone === 'function' ? structuredClone(value) : (JSON.parse(JSON.stringify(value)) as T);
  } catch {
    return value;
  }
}
