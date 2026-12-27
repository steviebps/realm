import { test, vi } from 'vitest';
import assert from 'node:assert/strict';
import { fireEvent, screen, waitFor, within } from '@testing-library/react';
import type { UserEvent } from '@testing-library/user-event';
import type { Catalog, Flag } from '../../models/response.ts';
import type { Bound } from '../../utils/constraints.ts';
import { defined } from '../../test/defined.ts';
import { renderWithApp } from '../../test/render.tsx';
import { FlagEditor } from './FlagEditor.tsx';

// The flag editor: each field and rule of a flag, what blocks review, and the flag it hands on to be reviewed.

/**
 * Renders the editor for flag, once its dialog has focused its first field: a click before then would lose its focus
 * to it.
 */
const renderEditor = async (
  flag: Flag,
  { catalog = {}, parentBounds = [] }: { catalog?: Catalog; parentBounds?: Bound[] } = {}
) => {
  const onReview = vi.fn<(flag: Flag) => void>();
  const onCancel = vi.fn<() => void>();
  const view = renderWithApp(
    <FlagEditor
      name="checkout.newFlow"
      flag={flag}
      catalog={catalog}
      attributes={['tenantId', 'version']}
      seeds={['spring']}
      parentBounds={parentBounds}
      onCancel={onCancel}
      onReview={onReview}
    />
  );
  await waitFor(() =>
    assert.ok(
      screen.getByRole('dialog').contains(document.activeElement) && document.activeElement?.tagName === 'BUTTON',
      'the first control has focus'
    )
  );
  return { ...view, onReview, onCancel };
};

/** Opens rule n (from 1), if it is closed, and returns it. */
const openRule = async (user: UserEvent, n: number) => {
  const [line] = rule(n).getAllByRole('button');
  if (line.getAttribute('aria-expanded') === 'false') await user.click(line);
  return rule(n);
};

/** A flag as the UI sends it, as JSON: without the fields the editor leaves undefined. */
const wire = (flag: Flag) => JSON.parse(JSON.stringify(flag)) as Flag;

const reviewButton = () => screen.getByRole('button', { name: 'Review changes' });

/** Clicks Review changes and returns the flag it handed on, which it must have, as it would be sent. */
const review = async (user: UserEvent, onReview: ReturnType<typeof vi.fn<(flag: Flag) => void>>) => {
  await user.click(reviewButton());
  assert.equal(onReview.mock.calls.length, 1, 'Review changes should hand the flag on');
  return wire(onReview.mock.calls[0][0]);
};

/** Clicks Review changes, as review does, and returns the flag's first rule, which it must have. */
const reviewRule = async (...args: Parameters<typeof review>) => defined((await review(...args)).targeting?.[0]);

/** Clicks Review changes, which must not hand the flag on, and returns the problems it lists. */
const refused = async (user: UserEvent, onReview: ReturnType<typeof vi.fn<(flag: Flag) => void>>) => {
  await user.click(reviewButton());
  assert.equal(onReview.mock.calls.length, 0, 'Review changes should not hand the flag on');
  return within(screen.getByRole('alert'))
    .getAllByRole('listitem')
    .map((li) => li.textContent);
};

/** Rule n (from 1), whose fields can be used once it is open (see openRule). */
const rule = (n: number) => within(screen.getByRole('region', { name: `Rule ${n}` }));

const RULE_ID = /^r-[0-9a-z]{6}$/;

test('the editor hands on the flag unchanged when nothing is edited', async () => {
  const flag: Flag = {
    type: 'string',
    value: 'standard',
    description: 'Which checkout to show',
    owner: 'payments',
    lifecycle: 'temporary',
    targeting: [{ id: 'r-pilot', clauses: [{ attribute: 'tenantId', op: 'in', values: ['t1'] }], value: 'express' }],
    constraints: { maxLength: 20 },
  };
  const { user, onReview } = await renderEditor(flag);
  assert.ok(screen.getByRole('dialog', { name: 'checkout.newFlow string' }));
  assert.deepEqual(await review(user, onReview), flag);
});

test('Cancel cancels without handing the flag on', async () => {
  const { user, onReview, onCancel } = await renderEditor({ type: 'boolean', value: false });
  await user.click(screen.getByRole('button', { name: 'Cancel' }));
  assert.equal(onCancel.mock.calls.length, 1);
  assert.equal(onReview.mock.calls.length, 0);
});

test('the editor serves a boolean default with a switch named by its label', async () => {
  const { user, onReview } = await renderEditor({ type: 'boolean', value: false });
  const toggle = screen.getByRole('switch', { name: 'Default (when no rule applies)' });
  await user.click(toggle);
  assert.equal(toggle.getAttribute('aria-checked'), 'true');
  assert.equal(toggle.textContent, 'true');
  assert.deepEqual(await review(user, onReview), { type: 'boolean', value: true });
});

test('the editor serves a number default as a number', async () => {
  const { user, onReview } = await renderEditor({ type: 'number', value: 0 });
  const input = screen.getByLabelText('Default (when no rule applies)');
  await user.type(input, '42');
  assert.equal((await review(user, onReview)).value, 42);
  // as a paste or the browser's own stepping sets it, whole
  fireEvent.change(input, { target: { value: '-2.5' } });
  assert.deepEqual(await review(user, onReview.mockClear()), { type: 'number', value: -2.5 });
});

// A browser reads a number field holding only "-" as '': the field must stay as typed, not turn into 0, so that a
// negative number can be typed sign first.
test('a number value can be emptied, which blocks review until it holds a number', async () => {
  const { user, onReview } = await renderEditor({ type: 'number', value: 5 });
  const input = screen.getByLabelText<HTMLInputElement>('Default (when no rule applies)');
  fireEvent.change(input, { target: { value: '' } });
  assert.equal(input.value, '');
  assert.equal(input.getAttribute('aria-invalid'), 'true');
  assert.equal(screen.getByText('Enter a number.').id, input.getAttribute('aria-describedby'));
  assert.equal(reviewButton().hasAttribute('disabled'), true);
  fireEvent.change(input, { target: { value: '-3' } });
  assert.deepEqual(await review(user, onReview), { type: 'number', value: -3 });
});

test("each rule's value is named Serve", async () => {
  const { user } = await renderEditor({ type: 'string', value: 'a', targeting: [{ id: 'r-a', value: 'b' }] });
  await openRule(user, 1);
  assert.equal(rule(1).getByRole<HTMLInputElement>('textbox', { name: 'Serve' }).value, 'b');
});

test('the editor serves a string default as typed', async () => {
  const { user, onReview } = await renderEditor({ type: 'string', value: '' });
  await user.type(screen.getByLabelText('Default (when no rule applies)'), 'express');
  assert.deepEqual(await review(user, onReview), { type: 'string', value: 'express' });
});

test('the editor serves a custom default as JSON, and refuses JSON that does not parse', async () => {
  const { user, onReview } = await renderEditor({ type: 'custom', value: {} });
  const input = screen.getByLabelText('Default (when no rule applies)');
  await user.clear(input);
  await user.type(input, '{{"limit": 3');
  assert.ok(screen.getByText(/^Invalid JSON:/));
  assert.equal((reviewButton() as HTMLButtonElement).disabled, true);
  await user.type(input, ', "tags": [[]}');
  assert.ok(!screen.queryByText(/^Invalid JSON:/));
  assert.deepEqual(await review(user, onReview), { type: 'custom', value: { limit: 3, tags: [] } });
});

test('the editor sets the description, owner, and lifecycle, and leaves out the ones emptied', async () => {
  const { user, onReview } = await renderEditor({ type: 'boolean', value: false, owner: 'growth' });
  await user.type(screen.getByLabelText('Description'), 'The new checkout');
  await user.clear(screen.getByLabelText('Owner'));
  await user.selectOptions(screen.getByLabelText('Lifecycle'), 'permanent');
  assert.deepEqual(await review(user, onReview), {
    type: 'boolean',
    value: false,
    description: 'The new checkout',
    lifecycle: 'permanent',
  });
});

test('the editor keeps a lifecycle it does not know', async () => {
  const { user, onReview } = await renderEditor({
    type: 'boolean',
    value: false,
    lifecycle: 'experiment' as Flag['lifecycle'],
  });
  assert.equal(screen.getByLabelText<HTMLSelectElement>('Lifecycle').value, 'experiment');
  assert.equal((await review(user, onReview)).lifecycle, 'experiment');
});

test('a new rule matches everyone, serves the default, and gets an id of its own', async () => {
  const { user, onReview } = await renderEditor({ type: 'boolean', value: true });
  await user.click(screen.getByRole('button', { name: 'Add rule' }));
  assert.ok(rule(1).getByText(/none: matches everyone/));
  const flag = await review(user, onReview);
  assert.equal(flag.targeting?.length, 1);
  const [added] = flag.targeting;
  assert.match(defined(added.id), RULE_ID);
  assert.deepEqual(added, { id: added.id, clauses: [], value: true });
});

test('a rule serves its value to the contexts its conditions match', async () => {
  const { user, onReview } = await renderEditor({ type: 'boolean', value: false });
  await user.click(screen.getByRole('button', { name: 'Add rule' }));
  await user.type(rule(1).getByLabelText('Description'), 'Pilot tenants');
  await user.click(rule(1).getByRole('button', { name: 'Add condition' }));
  await user.type(rule(1).getByLabelText('Attribute'), 'tenantId');
  await user.type(rule(1).getByPlaceholderText('Type a value and press Enter'), 't1{Enter}t2{Enter}');
  await user.selectOptions(rule(1).getByLabelText('Operator'), 'is not one of');
  await user.click(rule(1).getByRole('switch', { name: 'Serve' }));
  const added = await reviewRule(user, onReview);
  assert.deepEqual(added, {
    id: added.id,
    description: 'Pilot tenants',
    clauses: [{ attribute: 'tenantId', op: 'notIn', values: ['t1', 't2'] }],
    value: true,
  });
});

test('a version condition takes one version', async () => {
  const { user, onReview } = await renderEditor({
    type: 'boolean',
    value: false,
    targeting: [
      { id: 'r-a', clauses: [{ attribute: 'version', op: 'in', values: ['v1.0.0', 'v1.1.0'] }], value: true },
    ],
  });
  await openRule(user, 1);
  await user.selectOptions(rule(1).getByLabelText('Operator'), 'is at least version');
  const version = rule(1).getByLabelText('Version');
  assert.equal((version as HTMLInputElement).value, 'v1.0.0');
  await user.clear(version);
  await user.type(version, 'v1.2.0');
  assert.deepEqual((await review(user, onReview)).targeting, [
    { id: 'r-a', clauses: [{ attribute: 'version', op: 'semverGte', values: ['v1.2.0'] }], value: true },
  ]);
});

test('a condition without an attribute or values blocks review, and says why', async () => {
  const { user, onReview } = await renderEditor({ type: 'boolean', value: false });
  await user.click(screen.getByRole('button', { name: 'Add rule' }));
  await user.click(rule(1).getByRole('button', { name: 'Add condition' }));
  assert.deepEqual(await refused(user, onReview), [
    'Rule 1, condition 1: choose an attribute.',
    'Rule 1, condition 1: add at least one value.',
  ]);
  await user.click(rule(1).getByRole('button', { name: 'Remove condition' }));
  assert.ok(rule(1).getByText(/none: matches everyone/));
  await review(user, onReview);
});

test('rules move up and down, and the first and last go no further', async () => {
  const { user, onReview } = await renderEditor({
    type: 'number',
    value: 0,
    targeting: [
      { id: 'r-a', value: 1 },
      { id: 'r-b', value: 2 },
      { id: 'r-c', value: 3 },
    ],
  });
  assert.equal((await openRule(user, 3)).getByRole<HTMLButtonElement>('button', { name: 'Move down' }).disabled, true);
  assert.equal((await openRule(user, 1)).getByRole<HTMLButtonElement>('button', { name: 'Move up' }).disabled, true);
  await user.click(rule(1).getByRole('button', { name: 'Move down' }));
  await user.click((await openRule(user, 3)).getByRole('button', { name: 'Move up' }));
  assert.deepEqual(
    (await review(user, onReview)).targeting?.map((r) => r.id),
    ['r-b', 'r-c', 'r-a']
  );
});

test('deleting every rule leaves the flag without targeting', async () => {
  const { user, onReview } = await renderEditor({
    type: 'number',
    value: 0,
    targeting: [
      { id: 'r-a', value: 1 },
      { id: 'r-b', value: 2 },
    ],
  });
  await openRule(user, 1);
  await user.click(rule(1).getByRole('button', { name: 'Delete rule' }));
  assert.ok(!screen.queryByRole('region', { name: 'Rule 2' }));
  await openRule(user, 1);
  assert.equal(rule(1).getByDisplayValue<HTMLInputElement>('2').value, '2');
  await user.click(rule(1).getByRole('button', { name: 'Delete rule' }));
  assert.deepEqual(await review(user, onReview), { type: 'number', value: 0 });
});

test('deleting a rule whose value does not parse no longer blocks review', async () => {
  const { user, onReview } = await renderEditor({ type: 'custom', value: {}, targeting: [{ id: 'r-a', value: {} }] });
  await openRule(user, 1);
  const value = rule(1).getByDisplayValue('{}');
  await user.type(value, 'x');
  assert.equal((reviewButton() as HTMLButtonElement).disabled, true);
  await user.click(rule(1).getByRole('button', { name: 'Delete rule' }));
  assert.equal((reviewButton() as HTMLButtonElement).disabled, false);
  assert.deepEqual(await review(user, onReview), { type: 'custom', value: {} });
});

test('a gradual rollout serves a percentage, bucketed by an attribute, with a seed', async () => {
  const { user, onReview } = await renderEditor({
    type: 'boolean',
    value: false,
    targeting: [{ id: 'r-a', value: true }],
  });
  await openRule(user, 1);
  await user.click(rule(1).getByRole('switch', { name: 'Gradual rollout' }));
  fireEvent.change(rule(1).getByLabelText('10% of matching keys'), { target: { value: '25' } });
  await user.type(rule(1).getByLabelText('Bucket by'), 'tenantId');
  assert.ok(rule(1).getByLabelText('25% of matching tenantIds'));
  await user.type(rule(1).getByLabelText('Seed'), 'spring');
  assert.deepEqual((await review(user, onReview)).targeting, [
    { id: 'r-a', value: true, rollout: { percentage: 25, bucketBy: 'tenantId', seed: 'spring' } },
  ]);
});

test('turning a rollout off leaves the rule without one', async () => {
  const { user, onReview } = await renderEditor({
    type: 'boolean',
    value: false,
    targeting: [{ id: 'r-a', value: true, rollout: { percentage: 50, seed: 'spring' } }],
  });
  await openRule(user, 1);
  await user.click(rule(1).getByRole('switch', { name: 'Gradual rollout' }));
  assert.ok(!rule(1).queryByLabelText('Seed'));
  assert.deepEqual((await review(user, onReview)).targeting, [{ id: 'r-a', value: true }]);
});

test('a scheduled rule applies from its start until its end, read in the local time zone', async () => {
  const { user, onReview } = await renderEditor({
    type: 'boolean',
    value: false,
    targeting: [{ id: 'r-a', value: true }],
  });
  await openRule(user, 1);
  await user.click(rule(1).getByRole('switch', { name: 'Only during a window of time' }));
  fireEvent.change(rule(1).getByLabelText('Starts'), { target: { value: '2027-03-01T09:00' } });
  fireEvent.change(rule(1).getByLabelText('Ends'), { target: { value: '2027-03-02T17:30' } });
  const { schedule } = await reviewRule(user, onReview);
  assert.equal(Date.parse(defined(schedule?.start)), new Date('2027-03-01T09:00').getTime());
  assert.equal(Date.parse(defined(schedule?.end)), new Date('2027-03-02T17:30').getTime());
});

test('a schedule that ends before it starts, or has neither bound, blocks review', async () => {
  const { user, onReview } = await renderEditor({
    type: 'boolean',
    value: false,
    targeting: [{ id: 'r-a', value: true }],
  });
  await openRule(user, 1);
  await user.click(rule(1).getByRole('switch', { name: 'Only during a window of time' }));
  fireEvent.change(rule(1).getByLabelText('Starts'), { target: { value: '2027-03-02T09:00' } });
  fireEvent.change(rule(1).getByLabelText('Ends'), { target: { value: '2027-03-01T09:00' } });
  assert.deepEqual(await refused(user, onReview), ['Rule 1: the schedule must end after it starts.']);
  fireEvent.change(rule(1).getByLabelText('Starts'), { target: { value: '' } });
  fireEvent.change(rule(1).getByLabelText('Ends'), { target: { value: '' } });
  assert.deepEqual(await refused(user, onReview), ['Rule 1: set a start or an end for the schedule.']);
  fireEvent.change(rule(1).getByLabelText('Ends'), { target: { value: '2027-03-01T09:00' } });
  const { schedule } = await reviewRule(user, onReview);
  assert.deepEqual(Object.keys(defined(schedule)), ['end']);
});

test('turning targeting off keeps the rules, in pausedTargeting', async () => {
  const rules = [{ id: 'r-a', value: true }];
  const { user, onReview } = await renderEditor({ type: 'boolean', value: false, targeting: rules });
  assert.ok(!screen.queryByText(/Targeting is off/));
  await user.click(screen.getByLabelText('Turn targeting off'));
  assert.ok(screen.getByText(/Targeting is off/));
  assert.deepEqual(await review(user, onReview), { type: 'boolean', value: false, pausedTargeting: rules });
});

test('a rule added while targeting is off stays off, and turning targeting on applies every rule', async () => {
  const { user, onReview } = await renderEditor({
    type: 'boolean',
    value: false,
    pausedTargeting: [{ id: 'r-a', value: true }],
  });
  const paused = screen.getByLabelText<HTMLInputElement>('Turn targeting off');
  assert.equal(paused.checked, true);
  await user.click(screen.getByRole('button', { name: 'Add rule' }));
  await user.click(paused);
  const flag = await review(user, onReview);
  assert.equal(flag.pausedTargeting, undefined);
  assert.deepEqual(
    flag.targeting?.map((r) => r.id),
    ['r-a', flag.targeting?.[1].id]
  );
});

test('a rule added while targeting is off is handed on paused', async () => {
  const { user, onReview } = await renderEditor({
    type: 'boolean',
    value: false,
    pausedTargeting: [{ id: 'r-a', value: true }],
  });
  await user.click(screen.getByRole('button', { name: 'Add rule' }));
  const flag = await review(user, onReview);
  assert.equal(flag.targeting, undefined);
  assert.equal(flag.pausedTargeting?.length, 2);
});

test('sealing a flag sets sealed, and unsealing it leaves the key out', async () => {
  const { user, onReview } = await renderEditor({ type: 'boolean', value: false });
  const seal = screen.getByLabelText('Seal');
  await user.click(seal);
  assert.deepEqual(await review(user, onReview), { type: 'boolean', value: false, sealed: true });
  await user.click(seal);
  assert.deepEqual(await review(user, onReview.mockClear()), { type: 'boolean', value: false });
});

test('a boolean flag has no allowed values to set unless it or a parent constrains it', async () => {
  await renderEditor({ type: 'boolean', value: false });
  assert.ok(!screen.queryByRole('group', { name: 'Allowed values' }));
});

test('a number flag refuses a default outside its own minimum and maximum', async () => {
  const { user, onReview } = await renderEditor({ type: 'number', value: 0 });
  const allowed = within(screen.getByRole('group', { name: 'Allowed values' }));
  await user.type(allowed.getByLabelText('Minimum'), '1');
  await user.type(allowed.getByLabelText('Maximum'), '10');
  const input = screen.getByLabelText('Default (when no rule applies)');
  assert.equal(input.getAttribute('aria-invalid'), 'true');
  assert.ok(screen.getByText('Not allowed: 0 is less than the minimum, 1.'));
  assert.equal(input.getAttribute('min'), '1');
  assert.equal(input.getAttribute('max'), '10');
  assert.deepEqual(await refused(user, onReview), ['Default: 0 is less than the minimum, 1.']);
  await user.clear(input);
  await user.type(input, '5');
  assert.equal(input.getAttribute('aria-invalid'), null);
  assert.deepEqual(await review(user, onReview), {
    type: 'number',
    value: 5,
    constraints: { minimum: 1, maximum: 10 },
  });
});

test('a string flag limited to some values offers only those, and keeps a value saved before the limit', async () => {
  const { user, onReview } = await renderEditor({
    type: 'string',
    value: 'legacy',
    targeting: [{ id: 'r-a', value: 'x' }],
  });
  const allowed = within(screen.getByRole('group', { name: 'Allowed values' }));
  await user.type(allowed.getByLabelText('Only these values'), 'standard{Enter}express');
  const select = screen.getByLabelText<HTMLSelectElement>('Default (when no rule applies)');
  assert.deepEqual(
    [...select.options].map((o) => o.value),
    ['legacy', 'standard', 'express']
  );
  assert.deepEqual(await refused(user, onReview), [
    'Default: "legacy" is not one of the allowed values: "standard", "express".',
    'Rule 1: "x" is not one of the allowed values: "standard", "express".',
  ]);
  await user.selectOptions(select, 'express');
  await openRule(user, 1);
  await user.selectOptions(rule(1).getByDisplayValue('x'), 'standard');
  assert.deepEqual(await review(user, onReview), {
    type: 'string',
    value: 'express',
    targeting: [{ id: 'r-a', value: 'standard' }],
    constraints: { enum: ['standard', 'express'] },
  });
});

test('emptying the allowed values leaves the flag without constraints', async () => {
  const { user, onReview } = await renderEditor({ type: 'string', value: 'a', constraints: { enum: ['a', 'b'] } });
  await user.clear(screen.getByLabelText('Only these values'));
  assert.deepEqual(await review(user, onReview), { type: 'string', value: 'a' });
});

test('a custom flag refuses a schema that does not parse, or that realm does not check', async () => {
  const { user, onReview } = await renderEditor({ type: 'custom', value: {} });
  const schema = within(screen.getByRole('group', { name: 'Allowed values' })).getByLabelText('Schema');
  await user.type(schema, '{{"type": "object"');
  assert.ok(screen.getByText(/^Invalid JSON:/));
  assert.equal((reviewButton() as HTMLButtonElement).disabled, true);
  await user.type(schema, ', "pattern": "^a"}');
  assert.equal((reviewButton() as HTMLButtonElement).disabled, false);
  const [problem] = await refused(user, onReview);
  assert.match(problem, /^Allowed values: unknown keyword "pattern": realm checks only type, enum/);
});

test('a custom flag refuses a value its schema does not allow', async () => {
  const { user, onReview } = await renderEditor({ type: 'custom', value: { text: 'hi' } });
  const schema = within(screen.getByRole('group', { name: 'Allowed values' })).getByLabelText('Schema');
  await user.type(schema, '{{"type": "object", "required": [["limit"]}');
  assert.deepEqual(await refused(user, onReview), ['Default: required property "limit" is missing.']);
});

test('the constraints of the chambers above bind the value, and are listed by chamber', async () => {
  const { user, onReview } = await renderEditor(
    { type: 'number', value: 20 },
    { parentBounds: [{ path: '/prod/', schema: { maximum: 10 } }] }
  );
  const allowed = within(screen.getByRole('group', { name: 'Allowed values' }));
  assert.ok(allowed.getByText((_, el) => el?.tagName === 'LI' && el.textContent === 'Set by /prod/: at most 10'));
  const input = screen.getByLabelText('Default (when no rule applies)');
  assert.equal(input.getAttribute('max'), '10');
  assert.ok(screen.getByText('Not allowed: 20 is greater than the maximum, 10 (constraints of /prod/).'));
  assert.deepEqual(await refused(user, onReview), [
    'Default: 20 is greater than the maximum, 10 (constraints of /prod/).',
  ]);
});

test('a boolean flag a parent constrains shows the allowed values', async () => {
  await renderEditor({ type: 'boolean', value: false }, { parentBounds: [{ path: '/', schema: { enum: [false] } }] });
  assert.ok(screen.getByRole('group', { name: 'Allowed values' }));
  assert.ok(screen.getByText((_, el) => el?.tagName === 'LI' && el.textContent === 'Set by /: one of false'));
});

test('a parent that limits a string flag to some values limits what the editor offers', async () => {
  const { user, onReview } = await renderEditor(
    { type: 'string', value: 'standard' },
    { parentBounds: [{ path: '/prod/', schema: { enum: ['standard', 'express'] } }] }
  );
  const select = screen.getByLabelText<HTMLSelectElement>('Default (when no rule applies)');
  assert.deepEqual(
    [...select.options].map((o) => o.value),
    ['standard', 'express']
  );
  await user.selectOptions(select, 'express');
  assert.deepEqual(await review(user, onReview), { type: 'string', value: 'express' });
});

test("a condition's values can be picked by their catalog label", async () => {
  const { user, onReview } = await renderEditor(
    {
      type: 'boolean',
      value: false,
      targeting: [{ id: 'r-a', clauses: [{ attribute: 'tenantId', op: 'in', values: [] }], value: true }],
    },
    { catalog: { tenantId: { t1: 'Downtown', t2: 'Uptown' } } }
  );
  await openRule(user, 1);
  await user.type(rule(1).getByPlaceholderText('Search tenantId…'), 'downtown{Enter}');
  assert.ok(rule(1).getByRole('button', { name: 'Remove Downtown' }));
  assert.ok(rule(1).getByRole('button', { name: /Serve true where tenantId is Downtown/ }));
  assert.deepEqual((await reviewRule(user, onReview)).clauses, [{ attribute: 'tenantId', op: 'in', values: ['t1'] }]);
});

test('an emptied number field is explained as empty, not by the constraints of the number it held', async () => {
  await renderEditor({ type: 'number', value: 20, constraints: { maximum: 10 } });
  const input = screen.getByLabelText<HTMLInputElement>('Default (when no rule applies)');
  assert.ok(screen.getByText(/^Not allowed:/));
  fireEvent.change(input, { target: { value: '' } });
  assert.ok(screen.getByText('Enter a number.'));
  assert.ok(!screen.queryByText(/^Not allowed:/));
});

test('one rule is open at a time, and a new one opens itself', async () => {
  const { user } = await renderEditor({
    type: 'number',
    value: 0,
    targeting: [
      { id: 'r-a', value: 1 },
      { id: 'r-b', value: 2 },
    ],
  });
  const open = () =>
    screen
      .getAllByRole('region', { name: /^Rule \d$/ })
      .map((r) => within(r).getAllByRole('button')[0].getAttribute('aria-expanded'));
  assert.deepEqual(open(), ['false', 'false']);
  await openRule(user, 1);
  assert.deepEqual(open(), ['true', 'false']);
  await openRule(user, 2);
  assert.deepEqual(open(), ['false', 'true']);
  await user.click(screen.getByRole('button', { name: 'Add rule' }));
  assert.deepEqual(open(), ['false', 'false', 'true']);
});

test('a closed rule keeps a value half typed, and says why review is blocked', async () => {
  const { user } = await renderEditor({ type: 'custom', value: {}, targeting: [{ id: 'r-a', value: {} }] });
  await openRule(user, 1);
  await user.type(rule(1).getByLabelText('Serve'), 'x');
  await user.click(rule(1).getAllByRole('button')[0]);
  assert.ok(rule(1).getByText('Its value can’t be read yet.'));
  assert.equal((reviewButton() as HTMLButtonElement).disabled, true);
  assert.equal((await openRule(user, 1)).getByLabelText<HTMLTextAreaElement>('Serve').value, '{}x');
});

test('the flag is redrawn as it is edited', async () => {
  const { user } = await renderEditor({
    type: 'boolean',
    value: false,
    targeting: [{ id: 'r-a', value: true, rollout: { percentage: 10 } }],
  });
  const drawn = () =>
    within(screen.getByRole('list', { name: /^What checkout.newFlow serves/ }))
      .getAllByRole('listitem')
      .map((li) => li.textContent);
  assert.deepEqual(drawn(), ['true for 10% of keys', 'false for everyone else']);
  fireEvent.change((await openRule(user, 1)).getByLabelText('10% of matching keys'), { target: { value: '60' } });
  assert.deepEqual(drawn(), ['true for 60% of keys', 'false for everyone else']);
});
