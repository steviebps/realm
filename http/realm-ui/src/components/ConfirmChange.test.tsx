import { test, vi } from 'vitest';
import assert from 'node:assert/strict';
import { screen, within } from '@testing-library/react';
import type { Chamber } from '../models/response.ts';
import { renderWithApp } from '../test/render.tsx';
import { diffChambers } from '../utils/describe.ts';
import { ConfirmChange } from './ConfirmChange.tsx';

// The review of a change before it is saved: what changes, why it was re-applied, and saving it.

const before: Chamber = {
  rules: {
    beta: { type: 'boolean', value: false },
    color: { type: 'string', value: 'blue' },
  },
};
const after: Chamber = {
  rules: {
    beta: { type: 'boolean', value: true },
    limit: { type: 'number', value: 10 },
  },
};
const changes = diffChambers(before, after, {});

const props = (overrides: Partial<Omit<Parameters<typeof ConfirmChange>[0], 'onCancel' | 'onConfirm'>> = {}) => ({
  title: 'Update beta',
  changes,
  saving: false,
  onCancel: vi.fn(),
  onConfirm: vi.fn(),
  ...overrides,
});

const button = (name: string) => screen.getByRole<HTMLButtonElement>('button', { name });

test('the review lists each flag the change adds, removes, or changes, line by line', () => {
  renderWithApp(<ConfirmChange {...props()} />);
  const dialog = within(screen.getByRole('dialog'));
  assert.ok(dialog.getByText('Update beta'));
  const sections = dialog.getAllByRole('heading', { level: 4 }).map((h) => h.textContent);
  assert.deepEqual(sections, ['beta changed', 'color removed', 'limit added']);
  assert.ok(dialog.getByText('− Default: false'));
  assert.ok(dialog.getByText('+ Default: true'));
  assert.ok(dialog.getByText('− Default: "blue"'));
  assert.ok(dialog.getByText('Type: number', { exact: false }));
  assert.ok(dialog.getByText('+ Default: 10'));
  assert.ok(!dialog.queryByRole('alert'));
});

test('confirming saves and cancelling does not', async () => {
  const p = props();
  const { user } = renderWithApp(<ConfirmChange {...p} />);
  await user.click(button('Cancel'));
  assert.equal(p.onCancel.mock.calls.length, 1);
  assert.equal(p.onConfirm.mock.calls.length, 0);
  await user.click(button('Confirm and save'));
  assert.equal(p.onConfirm.mock.calls.length, 1);
});

test('a change that changes nothing cannot be saved', () => {
  renderWithApp(<ConfirmChange {...props({ changes: [] })} />);
  assert.ok(screen.getByText('No changes.'));
  assert.equal(button('Confirm and save').disabled, true);
  assert.equal(button('Cancel').disabled, false);
});

test('while saving, neither button can be pressed', () => {
  renderWithApp(<ConfirmChange {...props({ saving: true })} />);
  assert.equal(button('Confirm and save').disabled, true);
  assert.equal(button('Cancel').disabled, true);
});

test('the review closes only by its buttons, not by Escape', async () => {
  const p = props();
  const { user } = renderWithApp(<ConfirmChange {...p} />);
  assert.ok(!screen.queryByRole('button', { name: 'Close' }));
  await user.keyboard('{Escape}');
  assert.equal(p.onCancel.mock.calls.length, 0);
  assert.ok(screen.getByRole('dialog'));
});

test('a change re-applied after someone else saved says to review it again', () => {
  renderWithApp(<ConfirmChange {...props({ rebased: true })} />);
  const warning = screen.getByText(/Someone else changed this chamber while you were editing/);
  assert.match(warning.textContent ?? '', /please review it again\.$/);
  assert.doesNotMatch(warning.textContent ?? '', /They also changed/);
});

test('a re-applied change names the flag whose change by someone else it replaces', () => {
  renderWithApp(<ConfirmChange {...props({ rebased: true, overwrites: ['beta'] })} />);
  const warning = screen.getByText(/Someone else changed this chamber/);
  assert.match(
    warning.textContent ?? '',
    /They also changed a flag you are changing, and saving replaces what they did to it: beta\.$/
  );
});

test('a re-applied change names every flag whose change by someone else it replaces', () => {
  renderWithApp(<ConfirmChange {...props({ rebased: true, overwrites: ['beta', 'color'] })} />);
  const warning = screen.getByText(/Someone else changed this chamber/);
  assert.match(
    warning.textContent ?? '',
    /They also changed flags you are changing, and saving replaces what they did to them: beta, color\.$/
  );
});

test('the review shows why the last save failed, and can be confirmed again', async () => {
  const p = props({ error: 'chamber /prod/ is sealed' });
  const { user } = renderWithApp(<ConfirmChange {...p} />);
  assert.equal(screen.getByRole('alert').textContent, 'chamber /prod/ is sealed');
  await user.click(button('Confirm and save'));
  assert.equal(p.onConfirm.mock.calls.length, 1);
});
