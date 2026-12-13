import { test, vi } from 'vitest';
import assert from 'node:assert/strict';
import { useState } from 'react';
import { screen, waitFor, within } from '@testing-library/react';
import { FakeRealm, failure } from '../test/server.ts';
import { renderWithApp } from '../test/render.tsx';
import { HistoryDrawer } from './HistoryDrawer.tsx';

// A chamber's change history against a fake realm: each revision, who made it, and restoring one.

/** A fake realm whose /prod/ chamber was saved three times, the last by a delegate key for a user, then deleted. */
const withHistory = () => {
  const server = new FakeRealm()
    .seed({ '/prod/': { rules: {} } })
    .seed({ '/prod/': { rules: { beta: { type: 'boolean', value: true } } } })
    .seed({ '/prod/': { rules: { beta: { type: 'boolean', value: false } } } })
    .install();
  const revisions = server.history.get('/prod/')!;
  revisions[1] = { ...revisions[1], actor: 'key:backend (k1)', onBehalfOf: 'alex@example.com' };
  revisions.push({ revision: 4, time: '2026-01-01T00:04:00.000Z', actor: 'sam@example.com', operation: 'delete' });
  revisions.push({ revision: 5, time: '2026-01-01T00:05:00.000Z', actor: 'sam@example.com', operation: 'patch' });
  return server;
};

/** The revisions listed, newest first, each as the line naming it. */
const listed = () =>
  within(screen.getByRole('dialog'))
    .getAllByRole('listitem')
    .map((item) => item.querySelector('.font-medium')?.textContent);

test('the history lists revisions newest first, with who made each and the current one marked', async () => {
  withHistory();
  renderWithApp(<HistoryDrawer path="/prod/" open onClose={() => undefined} />);
  await screen.findByText(/#5 patched/);
  assert.deepEqual(listed(), [
    '#5 patched by sam@example.com(current)',
    '#4 deleted by sam@example.com',
    '#3 saved by seed@example.com',
    '#2 saved by key:backend (k1) for alex@example.com',
    '#1 saved by seed@example.com',
  ]);
  const [current] = within(screen.getByRole('dialog')).getAllByRole('listitem');
  assert.equal(current.querySelector('time')?.getAttribute('dateTime'), '2026-01-01T00:05:00.000Z');
});

test('the history says that the user a delegate key names is its claim, not verified', async () => {
  withHistory();
  renderWithApp(<HistoryDrawer path="/prod/" open onClose={() => undefined} />);
  const item = (await screen.findByText(/#2 saved/)).closest('li')!;
  assert.ok(within(item).getByText('named by the key, not verified by realm'));
  assert.equal(screen.getAllByText('named by the key, not verified by realm').length, 1);
});

test('the history offers to restore earlier revisions, but not the current one or a deletion', async () => {
  withHistory();
  const onRestore = vi.fn();
  const { user } = renderWithApp(<HistoryDrawer path="/prod/" open onClose={() => undefined} onRestore={onRestore} />);
  await screen.findByText(/#5 patched/);
  const restorable = within(screen.getByRole('dialog'))
    .getAllByRole('listitem')
    .filter((item) => within(item).queryByRole('button', { name: 'Restore…' }))
    .map((item) => item.querySelector('.font-medium')?.textContent?.split(' ')[0]);
  assert.deepEqual(restorable, ['#3', '#2', '#1']);

  await user.click(within(screen.getByText(/#2 saved/).closest('li')!).getByRole('button', { name: 'Restore…' }));
  assert.deepEqual(onRestore.mock.calls, [[2]]);
});

test('the history offers no restore to a user who cannot edit', async () => {
  withHistory();
  renderWithApp(<HistoryDrawer path="/prod/" open onClose={() => undefined} />);
  await screen.findByText(/#5 patched/);
  assert.ok(!screen.queryByRole('button', { name: 'Restore…' }));
});

/** The drawer closed, with a button that opens it, as the chamber view has. */
const Closed = () => {
  const [open, setOpen] = useState(false);
  return (
    <>
      <button onClick={() => setOpen(true)}>History</button>
      <HistoryDrawer path="/prod/" open={open} onClose={() => setOpen(false)} />
    </>
  );
};

test('the history is not read until it is opened', async () => {
  const server = withHistory();
  const { user } = renderWithApp(<Closed />);
  assert.equal(server.sent('GET', '/v1/history/prod/').length, 0);
  await user.click(screen.getByRole('button', { name: 'History' }));
  await screen.findByText(/#5 patched/);
  assert.equal(server.sent('GET', '/v1/history/prod/').length, 1);
});

test('the history says when no change is recorded', async () => {
  new FakeRealm().install();
  renderWithApp(<HistoryDrawer path="/staging/" open onClose={() => undefined} />);
  assert.ok(await screen.findByText('No changes recorded yet.'));
});

test('the history shows why it could not be read', async () => {
  new FakeRealm()
    .on((call) => (call.path.startsWith('/v1/history/') ? failure(403, 'you may not read /prod/') : undefined))
    .install();
  renderWithApp(<HistoryDrawer path="/prod/" open onClose={() => undefined} />);
  assert.ok(await screen.findByText('you may not read /prod/'));
  assert.ok(!screen.queryByText('No changes recorded yet.'));
});

test('the history shows why the last restore failed', async () => {
  withHistory();
  renderWithApp(
    <HistoryDrawer
      path="/prod/"
      open
      onClose={() => undefined}
      onRestore={() => undefined}
      error="Could not load revision #2: not found"
    />
  );
  assert.equal(screen.getByRole('alert').textContent, 'Could not load revision #2: not found');
  assert.ok(await screen.findByText(/#5 patched/));
});

test('the history closes with its close button or Escape', async () => {
  withHistory();
  const onClose = vi.fn();
  const { user } = renderWithApp(<HistoryDrawer path="/prod/" open onClose={onClose} />);
  await user.click(screen.getByRole('button', { name: 'Close menu' }));
  await user.keyboard('{Escape}');
  assert.equal(onClose.mock.calls.length, 2);
});

test('the history is named by its title, and out of reach while closed', async () => {
  withHistory();
  const { user } = renderWithApp(<Closed />);
  // Closed, a drawer is only moved off-screen: inert keeps the keyboard and screen readers out of it.
  const drawer = screen.getByRole('dialog', { name: 'Change history' });
  assert.equal(drawer.hasAttribute('inert'), true);
  await user.click(screen.getByRole('button', { name: 'History' }));
  assert.equal(drawer.hasAttribute('inert'), false);
  await user.keyboard('{Escape}');
  assert.equal(drawer.hasAttribute('inert'), true);
});

test('opening the history moves focus into it, and closing it gives focus back to the button that opened it', async () => {
  withHistory();
  const { user } = renderWithApp(<Closed />);
  const opener = screen.getByRole('button', { name: 'History' });
  const drawer = screen.getByRole('dialog', { name: 'Change history' });

  await user.click(opener);
  await waitFor(() => assert.ok(document.activeElement === drawer, 'the drawer has focus'));
  await user.keyboard('{Escape}');
  await waitFor(() => assert.ok(document.activeElement === opener, 'History has focus again'));

  await user.click(opener);
  await user.click(within(drawer).getByRole('button', { name: 'Close menu' }));
  await waitFor(() => assert.ok(document.activeElement === opener, 'History has focus again'));
});
