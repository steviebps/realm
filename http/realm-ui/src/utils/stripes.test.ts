import { test } from 'vitest';
import assert from 'node:assert/strict';
import type { Clause, Flag, FlagValue, TargetingRule } from '../models/response.ts';
import { formatTime } from './schedule.ts';
import { sayValue } from './describe.ts';
import { stripesOf } from './stripes.ts';

// A flag as stripes: which color, how much, and what each one says.

const off: Flag = { type: 'boolean', value: false };
const NOW = Date.parse('2026-06-15T12:00:00Z');
const MAY = '2026-05-01T00:00:00Z';
const JULY = '2026-07-01T00:00:00Z';

const says = (flag: Flag, catalog = {}) => stripesOf(flag, catalog, NOW).map((s) => `${sayValue(s.value)} ${s.who}`);

const clause = (op: string, ...values: string[]) => ({ attribute: 'tenantId', op, values }) as Clause;

test('a flag without rules is one stripe for everyone', () => {
  assert.deepEqual(stripesOf(off, {}, NOW), [
    { value: false, tone: 'cloth', percentage: 100, conditional: false, idle: false, who: 'for everyone' },
  ]);
});

test('each rule is a stripe above the default, in the order they are checked', () => {
  const flag: Flag = {
    ...off,
    targeting: [
      { value: true, clauses: [clause('in', 't1', 't2')] },
      {
        value: true,
        clauses: [clause('notIn', 't3'), { attribute: 'version', op: 'semverGte', values: ['4.2.0'] }],
        rollout: { percentage: 25, bucketBy: 'tenantId' },
      },
      { value: true, rollout: { percentage: 5 } },
      { value: true },
    ],
  };
  assert.deepEqual(says(flag, { tenantId: { t1: 'Acme' } }), [
    'true where tenantId is Acme or t2',
    'true for 25% of tenantIds where tenantId is not t3 and version is at least 4.2.0',
    'true for 5% of keys',
    'true for everyone',
    'false for no one now',
  ]);
  assert.deepEqual(
    stripesOf(flag, {}, NOW).map((s) => [s.percentage, s.conditional]),
    [
      [100, true],
      [25, true],
      [5, false],
      [100, false],
      [100, false],
    ]
  );
});

test('a condition naming many values says how many more there are', () => {
  const flag = (...values: string[]): Flag => ({
    ...off,
    targeting: [{ value: true, clauses: [clause('in', ...values)] }],
  });
  assert.equal(says(flag('a', 'b', 'c', 'd', 'e'))[0], 'true where tenantId is a, b, c, d, or e');
  assert.equal(says(flag('a', 'b', 'c', 'd', 'e', 'f', 'g'))[0], 'true where tenantId is a, b, c, d, or 3 more');
});

test('a condition still being written, or of a newer realm, is said as far as it goes', () => {
  const flag: Flag = {
    ...off,
    targeting: [
      { value: true, clauses: [{ attribute: '', op: 'in', values: [] }] },
      { value: true, clauses: [clause('endsWith', 'x')] },
    ],
  };
  assert.deepEqual(says(flag).slice(0, 2), ['true where … is …', 'true where tenantId endsWith x']);
});

test('a rule outside its schedule is idle', () => {
  const scheduled = (start?: string, end?: string): Flag => ({
    ...off,
    targeting: [{ value: true, schedule: { ...(start && { start }), ...(end && { end }) } }],
  });
  const first = (flag: Flag) => stripesOf(flag, {}, NOW)[0];
  assert.equal(first(scheduled(MAY, JULY)).idle, false);
  assert.equal(first(scheduled(JULY)).idle, true);
  assert.equal(first(scheduled(undefined, MAY)).idle, true);
  assert.deepEqual(says(scheduled(JULY)), [`true for everyone, from ${formatTime(JULY)}`, 'false for everyone now']);
  assert.equal(says(scheduled(undefined, MAY))[0], `true for everyone, until ${formatTime(MAY)} (ended)`);
});

test('every rule of a flag whose targeting is off is idle', () => {
  const flag: Flag = { ...off, pausedTargeting: [{ value: true }, { value: true, rollout: { percentage: 10 } }] };
  assert.deepEqual(
    stripesOf(flag, {}, NOW).map((s) => s.idle),
    [true, true, false]
  );
  assert.equal(says(flag)[2], 'false for everyone, while targeting is off');
});

test('a boolean is blue when true and blank when false, whichever is the default', () => {
  const tones = (value: boolean) =>
    stripesOf({ type: 'boolean', value, targeting: [{ value: !value }] }, {}, NOW).map((s) => s.tone);
  assert.deepEqual(tones(false), ['blue', 'cloth']);
  assert.deepEqual(tones(true), ['cloth', 'blue']);
});

test('each value of another type has a color, and equal values share it', () => {
  const values = (type: Flag['type'], value: FlagValue, ...rules: FlagValue[]) =>
    stripesOf({ type, value, targeting: rules.map((v) => ({ value: v })) }, {}, NOW).map((s) => s.tone);
  assert.deepEqual(values('string', 'a', 'b', 'c', 'b', 'a', 'd', 'e'), [
    'blue',
    'yellow',
    'blue',
    'pale',
    'ink',
    'blue',
    'pale',
  ]);
  assert.deepEqual(values('custom', { x: 1, y: 2 }, { y: 2, x: 1 }, { x: 2 }), ['pale', 'blue', 'pale']);
});

test('the default is for no one only while a rule surely applies to every context', () => {
  const rest = (rule: Partial<TargetingRule>) => says({ ...off, targeting: [{ value: true, ...rule }] }).at(-1);
  assert.equal(rest({}), 'false for no one now');
  assert.equal(rest({ schedule: { end: JULY } }), 'false for no one now');
  assert.equal(rest({ schedule: { start: JULY } }), 'false for everyone now');
  assert.equal(rest({ clauses: [clause('in', 't1')] }), 'false for everyone else');
  // a context without the attribute a rollout buckets by gets the default, even at 100%
  assert.equal(rest({ rollout: { percentage: 100, bucketBy: 'tenantId' } }), 'false for everyone else');
});
