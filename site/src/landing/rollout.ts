// The rollout a visitor plays with: 200 made-up stores, and what realm's own
// evaluator serves each.

import { bucket, evaluateChamber } from '../../../sdk/typescript/src/evaluate';
import type { Chamber, TargetingRule } from '../../../sdk/typescript/src/types';

const FLAG = 'new-checkout';

/** What the visitor has set. */
export interface Controls {
  readonly percentage: number;
  /** Whether beta stores have a rule of their own, before the rollout. */
  readonly beta: boolean;
  /** Whether targeting is on; when it is not, the rules are kept but paused. */
  readonly targeting: boolean;
}

/** A store that may have the new checkout. */
export interface Store {
  readonly key: string;
  readonly beta: boolean;
  /** Its place in the flag's rollout, in [0, 100). */
  readonly place: number;
}

/** The stores, in the order the page draws them. */
export const stores: readonly Store[] = Array.from({ length: 200 }, (_, i) => {
  const key = `store-${i + 1}`;
  return { key, beta: i % 16 === 5, place: bucket(FLAG, key) };
});

/** The controls the page opens with. */
export const initial: Controls = { percentage: 20, beta: true, targeting: true };

/**
 * The index of the store the page opens on: the first one the rollout reaches
 * as the visitor drags it up from where it starts.
 */
export const firstPick = stores.reduce((best, { beta, place }, i) => {
  const lowest = stores[best]?.place ?? Infinity;
  return !beta && place > initial.percentage && place < lowest ? i : best;
}, -1);

/** Whether each store has the new checkout, in the order of stores. */
export function evaluate(controls: Controls): boolean[] {
  const chamber = chamberOf(controls);
  return stores.map(({ key, beta }) => {
    const context = { key, attributes: { plan: beta ? 'beta' : 'standard' } };
    return evaluateChamber(chamber, context)[FLAG]?.value === true;
  });
}

function chamberOf({ percentage, beta, targeting }: Controls): Chamber {
  const rules: TargetingRule[] = [{ value: true, rollout: { percentage } }];
  if (beta) rules.unshift({ value: true, clauses: [{ attribute: 'plan', op: 'in', values: ['beta'] }] });
  return {
    rules: { [FLAG]: { type: 'boolean', value: false, [targeting ? 'targeting' : 'pausedTargeting']: rules } },
  };
}

/** How the flag whose stripes are the rules looks. */
export interface Banner {
  /** How much of its stripe the rollout fills, from 0 to 1. */
  readonly share: number;
  /** The classes its element has, by whether it has them now. */
  readonly classes: Readonly<Record<'paused' | 'no-beta' | 'past-half', boolean>>;
}

/** Draws controls as the stripes of a flag. */
export function banner({ percentage, beta, targeting }: Controls): Banner {
  return {
    share: percentage / 100,
    classes: { paused: !targeting, 'no-beta': !beta, 'past-half': percentage > 50 },
  };
}

/** What the page says, by the id of the element that says it. */
export type Words = Readonly<
  Record<'count' | 'store' | 'verdict' | 'why' | 'share' | 'otherwise', string>
>;

/**
 * Says who has the new checkout under controls, and why the store at index pick
 * does or does not. has is what evaluate returned.
 */
export function describe(controls: Controls, has: readonly boolean[], pick: number): Words {
  const store = stores[pick];
  if (!store) throw new RangeError(`there is no store ${pick}`);
  const picked = has[pick] ?? false;
  return {
    count: String(has.filter(Boolean).length),
    store: store.key,
    verdict: picked ? 'has it.' : 'does not have it.',
    why: explain(controls, store, picked),
    share: `for ${controls.percentage}% of ${controls.beta ? 'the rest' : 'stores'}`,
    otherwise: controls.targeting ? 'for everyone else' : 'for everyone, while targeting is off',
  };
}

function explain(controls: Controls, store: Store, has: boolean): string {
  if (!controls.targeting) {
    return 'With targeting off, every store gets the default. The rules are kept for when you turn it back on.';
  }
  if (store.beta && controls.beta) return 'It is a beta store, so the first rule decides, whatever the rollout.';
  const place = store.place.toFixed(1);
  const then = has ? 'keeps the feature as you go up from here' : `joins once you pass ${place}%, and then keeps it`;
  return `Its place in this rollout is always ${place} out of 100, so it ${then}.`;
}
