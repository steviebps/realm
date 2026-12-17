// Sets the flag values a ServerClient serves on the active OpenTelemetry
// span, through a trace API the application passes in. The Go SDK
// (pkg/evaluations.go) sets the same attributes; docs/design/monitoring.md
// says why these.

import { ruleName, ruleValue } from './evaluate.js';
import type { Flag } from './types.js';

/**
 * The part of OpenTelemetry's trace API (`trace` from `@opentelemetry/api`)
 * that a ServerClient uses, so that this package depends on no
 * OpenTelemetry package: pass `trace`.
 */
export interface Trace {
  getActiveSpan(): Span | undefined;
}

/** The part of an OpenTelemetry `Span` that a ServerClient uses. */
export interface Span {
  isRecording(): boolean;
  setAttributes(attributes: Record<string, string | number | boolean>): unknown;
}

type Attributes = Readonly<Record<string, string | number | boolean>>;

// What a flag's default, then each of its rules, sets on a span, so that
// the attributes of rule (servingRule's index, -1 for the default) are at
// rule + 1.
interface FlagAttributes {
  readonly key: string;
  readonly attributes: readonly Attributes[];
}

/**
 * The name a flag key's span attributes end in: every character outside
 * A-Z, a-z, 0-9, and _ becomes _, so that no monitoring tool reads a dot as
 * nesting or needs a name quoted.
 */
export function attributeName(key: string): string {
  return key.replace(/[^A-Za-z0-9_]/gu, '_');
}

/**
 * Sets each value served on the span active when it is served, when that
 * span records: `realm.rule.<name>`, the rule that served it, as
 * realm.flag.evaluations names it, and for a boolean or number flag,
 * `realm.flag.<name>`, the value (see attributeName).
 */
export class Spans {
  readonly #trace: Trace;
  // each flag's attributes, found on its first evaluation, so that setting
  // them after that builds nothing
  readonly #flags = new WeakMap<Flag, FlagAttributes>();

  constructor(trace: Trace) {
    this.#trace = trace;
  }

  /** Sets a value of flag, held at key, served by the rule at index rule (-1: its default), on the active span. */
  record(key: string, flag: Flag, rule: number): void {
    const span = this.#trace.getActiveSpan();
    if (!span?.isRecording()) return;
    let found = this.#flags.get(flag);
    if (!found || found.key !== key) {
      found = { key, attributes: attributesOf(key, flag) };
      this.#flags.set(flag, found);
    }
    span.setAttributes(found.attributes[rule + 1]!);
  }
}

function attributesOf(key: string, flag: Flag): Attributes[] {
  const name = attributeName(key);
  const rules = Array.isArray(flag.targeting) ? flag.targeting.length : 0;
  const attributes: Attributes[] = [];
  for (let i = -1; i < rules; i++) {
    const set: Record<string, string | number | boolean> = { [`realm.rule.${name}`]: ruleName(flag, i) };
    // the chamber was checked when it arrived, so the value is of the flag's type
    if (flag.type === 'boolean' || flag.type === 'number') set[`realm.flag.${name}`] = ruleValue(flag, i) as boolean | number;
    attributes.push(set);
  }
  return attributes;
}
