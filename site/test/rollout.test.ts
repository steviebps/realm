import { expect, test } from 'vitest';
import { describe, evaluate, firstPick, initial, stores, type Controls } from '../src/landing/rollout';

const at = (percentage: number, more?: Partial<Controls>): Controls => ({ ...initial, percentage, ...more });
const count = (controls: Controls) => evaluate(controls).filter(Boolean).length;

test('beta stores have the feature before the rollout starts, and every store at its end', () => {
  expect(count(at(0))).toBe(stores.filter((store) => store.beta).length);
  expect(count(at(0, { beta: false }))).toBe(0);
  expect(count(at(100))).toBe(stores.length);
});

test('a store that has the feature keeps it as the rollout goes up', () => {
  let before = evaluate(at(0));
  for (let percentage = 1; percentage <= 100; percentage++) {
    const now = evaluate(at(percentage));
    expect(before.every((had, i) => !had || now[i])).toBe(true);
    before = now;
  }
});

test('pausing targeting takes the feature from every store', () => {
  expect(count(at(100, { targeting: false }))).toBe(0);
});

test('the page opens on the next store the rollout reaches', () => {
  const without = evaluate(initial);
  expect(without[firstPick]).toBe(false);
  const place = stores[firstPick]?.place ?? NaN;
  const added = evaluate(at(Math.ceil(place))).flatMap((has, i) => (has && !without[i] ? [i] : []));
  expect(added).toContain(firstPick);
});

test('the page says what decided', () => {
  const why = (controls: Controls, pick = firstPick) => describe(controls, evaluate(controls), pick).why;
  const beta = stores.findIndex((store) => store.beta);
  expect(why(at(20))).toContain('joins once you pass 21.1%');
  expect(why(at(30))).toContain('keeps the feature');
  expect(why(at(100), beta)).toContain('first rule decides');
  expect(why(at(100, { beta: false }), beta)).toContain('keeps the feature');
  expect(why(at(30, { targeting: false }))).toContain('every store gets the default');
});
