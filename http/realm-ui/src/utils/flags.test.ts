/// <reference types="node" />
// The Node types are for the tests only; the app itself runs in the browser.
import { test } from 'vitest';
import assert from 'node:assert/strict';
import type { Flag } from '../models/response.ts';
import { defined } from '../test/defined.ts';
import {
  newRuleId,
  rulesOf,
  targetingPaused,
  validateFlag,
  withFields,
  withRules,
  withSealed,
  withTargetingPaused,
  withoutNullFlags,
} from './flags.ts';

test('withSealed sets the seal, and removes it entirely', () => {
  const flag: Flag = { type: 'boolean', value: false, targeting: [{ value: true }] };
  const sealed = withSealed(flag, true);
  assert.deepEqual(sealed, { type: 'boolean', value: false, sealed: true, targeting: [{ value: true }] });
  assert.equal(JSON.stringify(withSealed(sealed, false)), JSON.stringify(flag));
  assert.equal(JSON.stringify(withSealed(sealed, true)), JSON.stringify(sealed));
  assert.equal('sealed' in withSealed({ type: 'number', value: 1 }, false), false);
  // the input is not changed
  assert.equal(flag.sealed, undefined);
});

test('withTargetingPaused moves the rules between targeting and pausedTargeting, and back', () => {
  const rule = {
    id: 'pilots',
    clauses: [{ attribute: 'locationId', op: 'in' as const, values: ['loc-a'] }],
    value: true,
  };
  const flag: Flag = { type: 'boolean', value: false, sealed: true, targeting: [rule] };
  const off = withTargetingPaused(flag, true);
  assert.equal(
    JSON.stringify(off),
    '{"type":"boolean","value":false,"sealed":true,"pausedTargeting":[{"id":"pilots","clauses":[{"attribute":"locationId","op":"in","values":["loc-a"]}],"value":true}]}'
  );
  assert.equal(targetingPaused(off), true);
  assert.deepEqual(rulesOf(off), [rule]);
  assert.equal(JSON.stringify(withTargetingPaused(off, false)), JSON.stringify(flag));
  assert.equal(JSON.stringify(withTargetingPaused(off, true)), JSON.stringify(off));
  // the input is not changed
  assert.deepEqual(flag.targeting, [rule]);
  assert.equal('pausedTargeting' in flag, false);
});

test('a flag without rules is never paused, and has neither list', () => {
  const flag: Flag = { type: 'number', value: 1 };
  assert.equal(targetingPaused(flag), false);
  assert.equal(JSON.stringify(withTargetingPaused(flag, true)), '{"type":"number","value":1}');
  assert.equal(JSON.stringify(withRules({ ...flag, pausedTargeting: [] }, [], true)), '{"type":"number","value":1}');
});

test('rules in targeting win over paused ones, as SDKs serve them', () => {
  const flag: Flag = { type: 'string', value: 'a', targeting: [{ value: 'on' }], pausedTargeting: [{ value: 'off' }] };
  assert.equal(targetingPaused(flag), false);
  assert.deepEqual(rulesOf(flag), [{ value: 'on' }]);
  // editing keeps one list, so the server accepts the flag
  assert.equal(
    JSON.stringify(withRules(flag, rulesOf(flag), false)),
    '{"type":"string","value":"a","targeting":[{"value":"on"}]}'
  );
});

test('validateFlag checks paused rules', () => {
  const flag: Flag = { type: 'boolean', value: false, pausedTargeting: [{ value: true, schedule: {} }] };
  assert.deepEqual(validateFlag(flag), ['Rule 1: set a start or an end for the schedule.']);
});

test('withFields sets what a flag says about itself, and removes it entirely', () => {
  const flag: Flag = { type: 'number', value: 24, sealed: true, targeting: [{ value: 48 }] };
  const about = { description: 'How long an order is held', owner: 'ordering', lifecycle: 'permanent' as const };
  const described = withFields(flag, about);
  assert.deepEqual(described, { ...flag, ...about });
  const bare = withFields(described, { description: undefined, owner: undefined, lifecycle: undefined });
  assert.equal(JSON.stringify(bare), JSON.stringify(flag));
});

test('withoutNullFlags drops flags written as null, which serve nothing', () => {
  const on: Flag = { type: 'boolean', value: true };
  assert.deepEqual(withoutNullFlags({ rules: { on, gone: null } }), { rules: { on } });
  assert.equal(withoutNullFlags(null), null);
  assert.equal(withoutNullFlags(undefined), null);
});

test('newRuleId gives a new rule an id no other rule of the flag has', () => {
  const draws = [0, 0, 0.5];
  const random = () => defined(draws.shift());
  // 0 draws r-000000, which the paused rule has; 0.5 draws the next one
  const flag: Flag = { type: 'boolean', value: false, pausedTargeting: [{ id: 'r-000000', value: true }] };
  assert.equal(newRuleId(flag, random), 'r-i00000');
  assert.equal(draws.length, 0);
  assert.match(newRuleId(flag), /^r-[0-9a-z]{6}$/);
});
