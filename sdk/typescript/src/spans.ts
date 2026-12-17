// Sets the flag values a ServerClient serves on the active OpenTelemetry
// span, through a trace API the application passes in, as the Go SDK
// (pkg/evaluations.go) does; docs/design/monitoring.md says why these.

import { ruleName, ruleValue } from './evaluate.js';
import type { Flag } from './types.js';

/**
 * The part of OpenTelemetry's trace API (`trace` from `@opentelemetry/api`)
 * that a ServerClient uses, so that this package depends on no
 * OpenTelemetry package: pass `trace`.
 */
export interface Trace {
  /** The span of the current context, if any. */
  getActiveSpan(): Span | undefined;
}

/** The part of an OpenTelemetry `Span` that a ServerClient uses. */
export interface Span {
  /** Whether attributes set on the span are kept; nothing is set when not. */
  isRecording(): boolean;
  /** Sets an attribute, replacing any of the same name. */
  setAttribute(key: string, value: string | number | boolean): unknown;
}

// The names of a flag's span attributes, for the flag held at key.
interface Names {
  readonly key: string;
  readonly rule: string;
  // only boolean and number values are set
  readonly value: string | undefined;
}

/**
 * Sets each value served on the span active when it is served, when that
 * span records: `realm.rule.<name>`, the rule that served it, as
 * realm.flag.evaluations names it, and for a boolean or number flag,
 * `realm.flag.<name>`, the value.
 */
export class Spans {
  readonly #trace: Trace;
  // each flag's names, found on the first read a span records
  readonly #names = new WeakMap<Flag, Names>();

  constructor(trace: Trace) {
    this.#trace = trace;
  }

  /** Sets a value of flag, held at key, served by the rule at index rule (-1: its default), on the active span. */
  record(key: string, flag: Flag, rule: number): void {
    const span = this.#trace.getActiveSpan();
    if (!span?.isRecording()) return;
    let names = this.#names.get(flag);
    if (names?.key !== key) {
      names = namesOf(key, flag);
      this.#names.set(flag, names);
    }
    span.setAttribute(names.rule, ruleName(flag, rule));
    // the chamber was checked when it arrived, so the value is of the flag's type
    if (names.value) span.setAttribute(names.value, ruleValue(flag, rule) as boolean | number);
  }
}

function namesOf(key: string, flag: Flag): Names {
  // so that no monitoring tool reads a dot as nesting or needs a name quoted
  const name = key.replace(/[^A-Za-z0-9_]/gu, '_');
  const valued = flag.type === 'boolean' || flag.type === 'number';
  return { key, rule: `realm.rule.${name}`, value: valued ? `realm.flag.${name}` : undefined };
}
