/// <reference types="node" />
// The Node types are for the tests only; the app itself runs in the browser.
import { test } from 'vitest';
import assert from 'node:assert/strict';
import type { Chamber, FlagValue } from '../models/response.ts';
import { diffChambers, sayValue } from './describe.ts';

const chamber = (rules: Chamber['rules']): Chamber => ({ rules });

test('diffChambers shows a change of type', () => {
  const [change] = diffChambers(
    chamber({ limit: { type: 'number', value: 1 } }),
    chamber({ limit: { type: 'string', value: 1 } as never }),
    {}
  );
  assert.equal(change?.kind, 'changed');
  assert.deepEqual(change?.lines, [
    { kind: 'remove', text: 'Type: number' },
    { kind: 'add', text: 'Type: string' },
  ]);
});

test('diffChambers shows the whole definition of a flag whose type it does not know', () => {
  const date = (targeting: unknown) => ({ type: 'date', value: '2027-03-01', targeting }) as never;
  const [eu, us] = [
    'Definition: {"type":"date","value":"2027-03-01","targeting":{"eu":1}}',
    'Definition: {"type":"date","value":"2027-03-01","targeting":{"us":1}}',
  ];
  const lines = (before: Chamber['rules'], after: Chamber['rules']) =>
    diffChambers(chamber(before), chamber(after), {}).flatMap((c) => c.lines);
  assert.deepEqual(lines({}, { launch: date({ eu: 1 }) }), [{ kind: 'add', text: eu }]);
  assert.deepEqual(lines({ launch: date({ eu: 1 }) }, {}), [{ kind: 'remove', text: eu }]);
  assert.deepEqual(lines({ launch: date({ eu: 1 }) }, { launch: date({ us: 1 }) }), [
    { kind: 'remove', text: eu },
    { kind: 'add', text: us },
  ]);
  assert.deepEqual(lines({ launch: date({ eu: 1 }) }, { launch: { type: 'string', value: 'soon' } }), [
    { kind: 'remove', text: eu },
    { kind: 'add', text: 'Definition: {"type":"string","value":"soon"}' },
  ]);
});

test('diffChambers adds and removes flags named like Object.prototype members', () => {
  const flag = { type: 'boolean', value: true } as const;
  for (const name of ['constructor', 'toString', 'valueOf']) {
    const [added] = diffChambers(chamber({}), chamber({ [name]: flag }), {});
    assert.equal(added?.flag, name);
    assert.equal(added?.kind, 'added');
    const [removed] = diffChambers(chamber({ [name]: flag }), chamber({}), {});
    assert.equal(removed?.kind, 'removed');
  }
});

test('diffChambers shows a change of a rule id or description', () => {
  const before = chamber({ on: { type: 'boolean', value: false, targeting: [{ id: 'a', value: true }] } });
  const renamed = chamber({ on: { type: 'boolean', value: false, targeting: [{ id: 'b', value: true }] } });
  const described = chamber({
    on: { type: 'boolean', value: false, targeting: [{ id: 'a', description: 'beta users', value: true }] },
  });
  const [byId] = diffChambers(before, renamed, {});
  assert.deepEqual(
    byId?.lines.map((l) => l.text),
    ['Rule 1 (a): If everyone → serve true', 'Rule 1 (b): If everyone → serve true']
  );
  const [byDescription] = diffChambers(before, described, {});
  assert.equal(byDescription?.lines[1]?.text, 'Rule 1 (a): If everyone → serve true — beta users');
});

test('diffChambers lists added, removed, and unchanged flags', () => {
  const changes = diffChambers(
    chamber({ gone: { type: 'boolean', value: true }, kept: { type: 'boolean', value: true } }),
    chamber({ kept: { type: 'boolean', value: true }, fresh: { type: 'number', value: 2 } }),
    {}
  );
  assert.deepEqual(
    changes.map((c) => [c.flag, c.kind]),
    [
      ['fresh', 'added'],
      ['gone', 'removed'],
    ].sort()
  );
});

test('diffChambers lists the flags written as null that saving removes, and what is served instead', () => {
  const changes = diffChambers(
    chamber({ kept: { type: 'boolean', value: true } }),
    chamber({ kept: { type: 'boolean', value: false }, again: { type: 'number', value: 1 } }),
    {},
    [
      { name: 'beta', inherits: { path: '/', flag: { type: 'boolean', value: true } } },
      { name: 'gamma' },
      { name: 'delta', unknown: true },
      // defined again by the change: shown as added
      { name: 'again' },
    ]
  );
  assert.deepEqual(
    changes.map((c) => [c.flag, c.kind]),
    [
      ['again', 'added'],
      ['beta', 'removed'],
      ['delta', 'removed'],
      ['gamma', 'removed'],
      ['kept', 'changed'],
    ]
  );
  const lines = Object.fromEntries(changes.map((c) => [c.flag, c.lines]));
  assert.deepEqual(lines.beta, [
    { kind: 'remove', text: "Written as null: serves nothing here, hiding /'s definition" },
    { kind: 'info', text: "Saving removes it, so this chamber serves /'s definition:" },
    { kind: 'add', text: 'No targeting: every context gets true.' },
  ]);
  assert.deepEqual(lines.gamma, [
    { kind: 'remove', text: 'Written as null' },
    { kind: 'info', text: 'Saving removes it; what this chamber serves for it does not change' },
  ]);
  assert.deepEqual(lines.delta, [
    { kind: 'remove', text: 'Written as null' },
    { kind: 'info', text: "Saving removes it, so this chamber serves a parent chamber's definition, if one has it" },
  ]);
});

test('a value reads as what it is', () => {
  assert.deepEqual(
    [true, 12, 'hybrid', 'two words', '', 'true', '12', ' x', { a: 1 }].map((v) => sayValue(v as FlagValue)),
    ['true', '12', 'hybrid', 'two words', 'empty text', '"true"', '"12"', '" x"', '{"a":1}']
  );
  assert.equal(sayValue('x'.repeat(200)), `${'x'.repeat(120)}…`);
});
