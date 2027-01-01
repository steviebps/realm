import { expect, test } from 'vitest';
import { chambers, type Controls } from '../src/landing/inheritance';

// The values of /prod, t-42, harbor-street below it, and t-77.
test.each<[string, Controls, boolean[]]>([
  ['chambers inherit', { on: true, override: false, sealed: false }, [true, true, true, true]],
  ['an override reaches the chambers below it', { on: true, override: true, sealed: false }, [true, false, false, true]],
  ['a seal outranks an override', { on: true, override: true, sealed: true }, [true, true, true, true]],
  ['a seal does not change the value', { on: false, override: false, sealed: true }, [false, false, false, false]],
])('%s', (_, controls, values) => {
  expect(chambers(controls).map(({ on }) => on)).toEqual(values);
});

test('a chamber says where its value comes from', () => {
  const why = (controls: Controls) => chambers(controls).map((chamber) => chamber.why);
  expect(why({ on: true, override: true, sealed: false })).toEqual([
    'defined here',
    'defined here, overriding /prod',
    'from t-42',
    'from /prod',
  ]);
  expect(why({ on: true, override: true, sealed: true })[1]).toContain('is not served');
});

test('a chamber has a value of its own only where that value is served', () => {
  const own = (controls: Controls) => chambers(controls).map((chamber) => chamber.own);
  expect(own({ on: true, override: false, sealed: false })).toEqual([true, false, false, false]);
  expect(own({ on: true, override: true, sealed: false })).toEqual([true, true, false, false]);
  expect(own({ on: true, override: true, sealed: true })).toEqual([true, false, false, false]);
});
