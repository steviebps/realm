// What the Go SDK refuses when it reads a chamber: a port of what
// json.Unmarshal into realm.Chamber rejects (Flag.UnmarshalJSON in
// pkg/flag.go; the Clause, Rollout, Schedule, and targeting rule decoding in
// pkg/targeting.go; Rule in pkg/rule.go), so that both SDKs refuse the same
// chambers. sdk/conformance/evaluation.json's "refused" holds the cases both
// run. Like Go's reads (and unlike the server's writes), it accepts what a
// newer server may send: a flag of a type this SDK does not know is not
// read (it cannot be served), a clause with an operator it does not know is
// not read (it never matches), and fields it does not know are ignored. A
// null among a clause's values is read as "", as Go reads it (see hasValue
// in evaluate.ts).
//
// One difference remains: field names are matched exactly, where Go's
// encoding/json also matches them in another case ("Type" for "type"), so a
// chamber spelling a field so is read differently by the two SDKs. The
// server writes every chamber it stores with the names as documented, so
// only a chamber built by hand can tell the difference.

import { canonical, parse } from './semver.js';
import { isRecord } from './snapshot.js';
import { RealmError } from './transport.js';
import type { Chamber, FlagType, Operator, Schedule } from './types.js';

const flagTypes: ReadonlySet<unknown> = new Set<FlagType>(['string', 'number', 'boolean', 'custom']);

/** Reports whether type is one of the flag types this SDK knows. */
export function isFlagType(type: unknown): type is FlagType {
  return flagTypes.has(type);
}

const operators: ReadonlySet<unknown> = new Set<Operator>(['in', 'notIn', 'startsWith', 'semverGte', 'semverLte']);

/** Reports whether op is one of the operators this SDK knows; a clause with another never matches. */
export function isOperator(op: unknown): op is Operator {
  return operators.has(op);
}

// The chambers checkChamber has found valid. Chambers are not mutated once
// received.
const valid = new WeakSet<Chamber>();

/**
 * Returns chamber, or throws a RealmError naming the first flag the Go SDK
 * would refuse to read: one bad flag refuses the whole chamber, as it does
 * in Go. A chamber without rules has no flags.
 */
export function checkChamber(chamber: Chamber): Chamber {
  if (valid.has(chamber)) return chamber;
  const rules: unknown = chamber.rules ?? {};
  if (!isRecord(rules)) throw new RealmError('the rules of a chamber must be an object');
  for (const [key, flag] of Object.entries(rules)) {
    // a flag written as null hides its parents' definitions, and serves nothing
    if (flag === null) continue;
    const problem = flagProblem(flag);
    if (problem !== undefined) throw new RealmError(`flag ${JSON.stringify(key)}: ${problem}`);
  }
  valid.add(chamber);
  return chamber;
}

// The fields of a flag, a targeting rule, a rollout, or a clause that Go
// decodes into a string or a bool, which must have that type when present
// and not null (Go decodes a null as nothing).
const flagFields = [
  ['type', 'string'],
  ['description', 'string'],
  ['owner', 'string'],
  ['lifecycle', 'string'],
  ['sealed', 'boolean'],
] as const;
const ruleFields = [
  ['id', 'string'],
  ['description', 'string'],
] as const;
const rolloutFields = [
  ['bucketBy', 'string'],
  ['seed', 'string'],
] as const;
const clauseFields = [
  ['attribute', 'string'],
  ['op', 'string'],
] as const;

// fieldsProblem reports the first field of fields that o holds with a type
// other than the one given.
function fieldsProblem(o: Record<string, unknown>, fields: readonly (readonly [string, string])[]): string | undefined {
  for (const [name, type] of fields) {
    const v = o[name];
    if (v !== undefined && v !== null && typeof v !== type) return `${name} must be a ${type}`;
  }
  return undefined;
}

// Fields earlier releases removed, which a flag of a known type must not
// hold, with migration guidance (removedFlagFields in pkg/flag.go).
const removedFlagFields = [
  [
    'overrides',
    'version overrides were replaced by targeting rules with semverGte/semverLte clauses on the "version" attribute',
  ],
  ['rollout', 'flag-level rollouts were replaced by a rollout on a targeting rule'],
] as const;

// flagProblem says why the Go SDK refuses to read flag, or returns undefined
// when it reads it.
function flagProblem(flag: unknown): string | undefined {
  if (!isRecord(flag)) return 'a flag must be an object';
  const fields = fieldsProblem(flag, flagFields);
  if (fields !== undefined) return fields;
  const type = flag.type;
  // a newer server's type: kept, but not read
  if (!isFlagType(type)) return undefined;
  if (flag.value === undefined || flag.value === null) {
    return `value cannot be empty/nil with type specified as: "${type}"`;
  }
  const value = valueProblem(flag.value, type);
  if (value !== undefined) return `default value: ${value}`;
  for (const [field, guidance] of removedFlagFields) {
    if (Object.hasOwn(flag, field)) return `"${field}" is no longer supported: ${guidance}`;
  }
  const targeting = targetingProblem(flag.targeting, type);
  if (targeting !== undefined) return targeting;
  const paused = targetingProblem(flag.pausedTargeting, type);
  if (paused !== undefined) return `pausedTargeting: ${paused}`;
  return undefined;
}

// valueProblem says why value, which is not null, is not one of type: a
// number must be one Go can hold (JSON.parse reads 1e400 as Infinity).
function valueProblem(value: unknown, type: FlagType): string | undefined {
  const ok =
    type === 'custom' ||
    (type === 'number' ? typeof value === 'number' && Number.isFinite(value) : typeof value === type);
  return ok ? undefined : `${JSON.stringify(value)} is not a ${type}`;
}

// targetingProblem says why the Go SDK refuses rules, the targeting rules
// (or paused ones) of a flag of type.
function targetingProblem(rules: unknown, type: FlagType): string | undefined {
  if (rules === undefined || rules === null) return undefined;
  if (!Array.isArray(rules)) return 'targeting must be an array';
  const ids = new Set<string>();
  for (const [i, rule] of rules.entries()) {
    // Go names a rule by its id, or its position when it has none
    const name = isRecord(rule) && typeof rule.id === 'string' && rule.id !== '' ? rule.id : `#${i + 1}`;
    const problem = ruleProblem(rule, type, ids);
    if (problem !== undefined) return `targeting rule ${name}: ${problem}`;
  }
  return undefined;
}

// ruleProblem says why the Go SDK refuses rule, a targeting rule of a flag
// of type, after the rules whose ids are in ids (to which it adds its own).
function ruleProblem(rule: unknown, type: FlagType, ids: Set<string>): string | undefined {
  // Go reads a null rule as one without a value
  if (rule === null) return 'value cannot be empty/nil';
  if (!isRecord(rule)) return 'a targeting rule must be an object';
  const fields = fieldsProblem(rule, ruleFields);
  if (fields !== undefined) return fields;
  if (typeof rule.id === 'string' && rule.id !== '') {
    if (ids.has(rule.id)) return 'its id is not unique';
    ids.add(rule.id);
  }
  if (rule.value === undefined) return 'value cannot be empty/nil';
  // a custom value may be null
  if (rule.value === null) {
    if (type !== 'custom') return `value cannot be null with type specified as: "${type}"`;
  } else {
    const value = valueProblem(rule.value, type);
    if (value !== undefined) return value;
  }
  if (rule.clauses !== undefined && rule.clauses !== null) {
    if (!Array.isArray(rule.clauses)) return 'clauses must be an array';
    for (const clause of rule.clauses) {
      const problem = clauseProblem(clause);
      if (problem !== undefined) return problem;
    }
  }
  if (rule.rollout !== undefined && rule.rollout !== null) {
    const problem = rolloutProblem(rule.rollout);
    if (problem !== undefined) return problem;
  }
  if (rule.schedule !== undefined && rule.schedule !== null) {
    const problem = scheduleProblem(rule.schedule);
    if (problem !== undefined) return problem;
  }
  return undefined;
}

// clauseProblem says why the Go SDK refuses clause.
function clauseProblem(clause: unknown): string | undefined {
  if (clause === null) return 'clauses must not be null';
  if (!isRecord(clause)) return 'a clause must be an object';
  const fields = fieldsProblem(clause, clauseFields);
  if (fields !== undefined) return `clause: ${fields}`;
  // a newer server's operator (or none): kept, but not read, and never matches
  if (!isOperator(clause.op)) return undefined;
  const attribute = typeof clause.attribute === 'string' ? clause.attribute : '';
  if (attribute === '') return 'clause attribute cannot be empty';
  const on = `clause on ${JSON.stringify(attribute)}`;
  const values = clause.values ?? [];
  // Go reads a null value as ""
  if (!Array.isArray(values) || !values.every((v) => v === null || typeof v === 'string')) {
    return `${on}: values must be an array of strings`;
  }
  if (values.length === 0) return `${on} must have at least one value`;
  if (clause.op === 'semverGte' || clause.op === 'semverLte') {
    if (values.length !== 1) return `${on}: operator "${clause.op}" takes exactly one value`;
    const bound = (values[0] as string | null) ?? '';
    if (!parse(canonical(bound))) return `${on}: ${JSON.stringify(bound)} is not a valid semantic version`;
  }
  return undefined;
}

// rolloutProblem says why the Go SDK refuses rollout, which is not null.
function rolloutProblem(rollout: unknown): string | undefined {
  if (!isRecord(rollout)) return 'rollout must be an object';
  const fields = fieldsProblem(rollout, rolloutFields);
  if (fields !== undefined) return `rollout: ${fields}`;
  const percentage = rollout.percentage;
  // Go reads a missing or null percentage as 0
  if (percentage === undefined || percentage === null) return undefined;
  if (typeof percentage !== 'number') return 'rollout percentage must be a number';
  if (!(percentage >= 0 && percentage <= 100)) {
    return `rollout percentage ${JSON.stringify(percentage)} is not within the range [0,100]`;
  }
  return undefined;
}

// scheduleProblem says why the Go SDK refuses schedule, which is not null.
function scheduleProblem(schedule: unknown): string | undefined {
  if (!isRecord(schedule)) return 'schedule must be an object';
  const bounds: number[] = [];
  for (const name of ['start', 'end'] as const) {
    const s = schedule[name];
    if (s === undefined || s === null) {
      bounds.push(zeroTime);
      continue;
    }
    const t = typeof s === 'string' ? parseTime(s) : undefined;
    if (t === undefined) return `schedule ${name} ${JSON.stringify(s)} is not an RFC 3339 time`;
    if (!t.millisecond) return `schedule time ${JSON.stringify(s)} is more precise than a millisecond`;
    // Go cannot write an offset of 24 hours or more, so refuses to read one
    if (Math.abs(t.offsetMinutes) >= 24 * 60) {
      return `schedule time ${JSON.stringify(s)} has a time zone offset of 24 hours or more`;
    }
    bounds.push(t.ms);
  }
  const [start, end] = bounds as [number, number];
  if (start === zeroTime && end === zeroTime) return 'schedule must have a start or an end';
  if (start !== zeroTime && end !== zeroTime && !(start < end)) return 'schedule end must be after its start';
  return undefined;
}

// Parsed schedule bounds, so evaluation parses each schedule once rather
// than on every call. Chambers are not mutated once received.
const parsedSchedules = new WeakMap<Schedule, readonly [number, number]>();

/**
 * The bounds of schedule, a valid one (see checkChamber), in milliseconds
 * since the epoch: -Infinity for no start, Infinity for no end. As in Go, a
 * bound at Go's zero time, 0001-01-01T00:00:00Z, is no bound.
 */
export function scheduleBounds(schedule: Schedule): readonly [number, number] {
  let bounds = parsedSchedules.get(schedule);
  if (!bounds) {
    const bound = (s: string | null | undefined, none: number) => {
      const ms = typeof s === 'string' ? parseTime(s)?.ms : undefined;
      return ms === undefined || ms === zeroTime ? none : ms;
    };
    bounds = [bound(schedule.start, -Infinity), bound(schedule.end, Infinity)];
    parsedSchedules.set(schedule, bounds);
  }
  return bounds;
}

// The format of the times Go reads (time.Parse with time.RFC3339, which is
// looser than RFC 3339): the hour may have one digit, the fraction of a
// second any number, after a period or a comma.
const rfc3339 = /^(\d{4})-(\d{2})-(\d{2})T(\d{1,2}):(\d{2}):(\d{2})(?:[.,](\d+))?(?:Z|([+-])(\d{2}):(\d{2}))$/;

// The milliseconds since the epoch of Go's zero time, 0001-01-01T00:00:00Z,
// which Go reads as no bound.
const zeroTime = daysFromCivil(1, 1, 1) * 86_400_000;

/**
 * Parses s as Go reads an RFC 3339 time, returning its milliseconds since
 * the epoch, whether it is a whole millisecond (Go's nanoseconds are
 * truncated to 9 digits first), and its time zone offset in minutes, or
 * undefined when Go refuses it.
 */
export function parseTime(s: string): { ms: number; millisecond: boolean; offsetMinutes: number } | undefined {
  const m = rfc3339.exec(s);
  if (!m) return undefined;
  const [year, month, day, hour, minute, second] = m.slice(1, 7).map(Number) as [
    number,
    number,
    number,
    number,
    number,
    number,
  ];
  if (month < 1 || month > 12 || day < 1 || day > daysIn(year, month)) return undefined;
  if (hour > 23 || minute > 59 || second > 59) return undefined;
  const fraction = (m[7] ?? '').slice(0, 9).padEnd(9, '0');
  let offsetMinutes = 0;
  if (m[8] !== undefined) {
    const oh = Number(m[9]);
    const om = Number(m[10]);
    // time.Parse allows up to 24:60 (a schedule refuses 24 hours or more)
    if (oh > 24 || om > 60) return undefined;
    offsetMinutes = (m[8] === '-' ? -1 : 1) * (oh * 60 + om);
  }
  const offset = offsetMinutes * 60_000;
  const ms =
    daysFromCivil(year, month, day) * 86_400_000 +
    ((hour * 60 + minute) * 60 + second) * 1000 +
    Number(fraction.slice(0, 3)) -
    offset;
  return { ms, millisecond: /^0*$/.test(fraction.slice(3)), offsetMinutes };
}

function daysIn(year: number, month: number): number {
  if (month === 2) return year % 4 === 0 && (year % 100 !== 0 || year % 400 === 0) ? 29 : 28;
  return [4, 6, 9, 11].includes(month) ? 30 : 31;
}

// daysFromCivil returns the days since 1970-01-01 of a date in the
// proleptic Gregorian calendar, as Go counts them (for any year, unlike
// Date.UTC, which reads years 0 to 99 as 1900 to 1999).
function daysFromCivil(year: number, month: number, day: number): number {
  const y = month <= 2 ? year - 1 : year;
  const era = Math.floor(y / 400);
  const yoe = y - era * 400;
  const doy = Math.floor((153 * (month + (month > 2 ? -3 : 9)) + 2) / 5) + day - 1;
  const doe = yoe * 365 + Math.floor(yoe / 4) - Math.floor(yoe / 100) + doy;
  return era * 146097 + doe - 719468;
}
