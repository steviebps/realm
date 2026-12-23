// What a flag looks like drawn as a flag: a stripe for each targeting rule, in the order they are checked, then one for
// the default. Each stripe carries the words that say the same thing (see sayWho).

import type { Catalog, Flag, FlagValue } from '../models/response';
import { same, sayWho } from './describe.ts';
import { rulesOf, targetingPaused } from './flags.ts';
import { scheduleActive } from './schedule.ts';

/** The colors a value may have, each a color of the palette in index.css. */
export type Tone = 'blue' | 'yellow' | 'ink' | 'pale' | 'cloth';

export type Stripe = {
  value: FlagValue;
  tone: Tone;
  /** How much of the contexts the rule matches get the value, from 0 to 100. */
  percentage: number;
  /** Whether the rule has conditions, so only some contexts match it. */
  conditional: boolean;
  /** Whether the rule isn't applied now: targeting is off, or its schedule hasn't started or has ended. */
  idle: boolean;
  /** Who gets the value, and when: "for 25% of tenantIds where version is at least 4.2.0". */
  who: string;
};

/**
 * Returns the tone of each value flag serves. A boolean is blue when true and blank when false, everywhere; other types
 * have a pale default, and a color for each further value in the order the rules serve them, repeating after three.
 */
const tonesOf = (flag: Flag): ((value: FlagValue) => Tone) => {
  if (flag.type === 'boolean') return (value) => (value === true ? 'blue' : 'cloth');
  const others: FlagValue[] = [];
  for (const { value } of rulesOf(flag)) {
    if (!same(value, flag.value) && !others.some((v) => same(v, value))) others.push(value);
  }
  const tones = ['blue', 'yellow', 'ink'] as const;
  return (value) => (same(value, flag.value) ? 'pale' : tones[others.findIndex((v) => same(v, value)) % tones.length]);
};

/** The stripes of flag at now, top to bottom; the last is its default. */
export const stripesOf = (flag: Flag, catalog: Catalog, now = Date.now()): Stripe[] => {
  const paused = targetingPaused(flag);
  const toneOf = tonesOf(flag);
  const rules = rulesOf(flag).map((rule): Stripe => ({
    value: rule.value,
    tone: toneOf(rule.value),
    percentage: rule.rollout?.percentage ?? 100,
    conditional: !!rule.clauses?.length,
    idle: paused || (!!rule.schedule && !scheduleActive(rule.schedule, now)),
    who: sayWho(rule, catalog, now),
  }));
  const rest = paused
    ? 'for everyone, while targeting is off'
    : rules.length === 0
      ? 'for everyone'
      : rules.every((r) => r.idle)
        ? 'for everyone now'
        : // a rollout, even of 100%, passes over contexts without the attribute it buckets by
          rulesOf(flag).some((r, i) => !r.rollout && !rules[i].conditional && !rules[i].idle)
          ? 'for no one now'
          : 'for everyone else';
  return [
    ...rules,
    { value: flag.value, tone: toneOf(flag.value), percentage: 100, conditional: false, idle: false, who: rest },
  ];
};
