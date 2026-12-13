import { test, vi } from 'vitest';
import assert from 'node:assert/strict';
import { screen, waitFor, within } from '@testing-library/react';
import type { ListedGrant, StoredGrant } from '../models/response.ts';
import { FakeRealm, failure, signedIn } from '../test/server.ts';
import { renderApp } from '../test/render.tsx';

// The Access page's grants against a fake realm: the stored grants an admin adds and removes, and the config's,
// which only the config changes.

const stored: StoredGrant = {
  id: 'g1',
  role: 'editor',
  emails: ['dev@other.io'],
  paths: ['/prod/'],
  createdAt: '2026-01-01T12:00:00Z',
  createdBy: 'sam@example.com',
};

const fromConfig: ListedGrant[] = [
  { source: 'config', role: 'admin', emails: ['sam@example.com'] },
  { source: 'config', role: 'viewer', domains: ['example.com'] },
];

/** A fake realm an admin is signed in to, with a stored grant and the config's. */
const realm = () => {
  const server = new FakeRealm().seed({ '/': { rules: {} } }).install();
  server.me = signedIn({ role: 'admin' });
  server.storedGrants = [stored];
  server.configGrants = fromConfig;
  return server;
};

/** The grants table's rows, without the header row. */
const rows = () =>
  within(screen.getByRole('table', { name: 'Grants' }))
    .getAllByRole('row')
    .slice(1);

/** The grants table's rows, as their cells' text. */
const table = () =>
  rows().map((r) =>
    within(r)
      .getAllByRole('cell')
      .map((c) => c.textContent?.trim())
  );

/** The access log's newest entry, described. */
const newestEntry = () =>
  within(within(screen.getByRole('table', { name: 'Access log' })).getAllByRole('row')[1]).getAllByRole('cell')[3]
    .textContent;

test('the page lists the stored grants, then the config’s, which only the config changes', async () => {
  realm();
  renderApp('/_realm/access');
  await screen.findByRole('table', { name: 'Grants' });
  assert.deepEqual(table(), [
    [
      'editor',
      'dev@other.io, on /prod/',
      `Added by sam@example.com on ${new Date(stored.createdAt).toLocaleDateString()}`,
      'Remove',
    ],
    ['admin', 'sam@example.com, on every chamber', 'The config', ''],
    ['viewer', 'domain example.com, on every chamber', 'The config', ''],
  ]);
  assert.equal(within(rows()[0]).getAllByRole('button').length, 1);
  assert.equal(within(rows()[1]).queryAllByRole('button').length, 0);
});

test('an admin adds a grant, which the list and the log show at once', async () => {
  const server = realm();
  const { user } = renderApp('/_realm/access');
  await screen.findByRole('table', { name: 'Grants' });

  const form = within(screen.getByRole('form', { name: 'Add a grant' }));
  await user.selectOptions(form.getByLabelText('Role'), 'viewer');
  await user.type(form.getByLabelText('Emails'), 'a@partner.io, b@partner.io');
  await user.type(form.getByLabelText('Groups'), 'example:support');
  await user.type(form.getByLabelText('Chamber paths'), '/prod/, /staging/');
  await user.click(form.getByRole('button', { name: 'Add grant' }));

  await waitFor(() => assert.equal(server.sent('POST', '/v1/grants').length, 1));
  assert.deepEqual(server.sent('POST', '/v1/grants')[0].body, {
    role: 'viewer',
    emails: ['a@partner.io', 'b@partner.io'],
    groups: ['example:support'],
    paths: ['/prod/', '/staging/'],
  });
  await waitFor(() => assert.equal(rows().length, 4));
  assert.deepEqual(table()[1].slice(0, 2), [
    'viewer',
    'a@partner.io, b@partner.io, group example:support, on /prod/, /staging/',
  ]);
  await waitFor(() =>
    assert.equal(
      newestEntry(),
      'Granted viewer to a@partner.io, b@partner.io, group example:support, on /prod/, /staging/'
    )
  );
  // the form is ready for the next grant
  assert.equal(form.getByLabelText<HTMLInputElement>('Emails').value, '');
});

test('a grant must name someone before it can be added', async () => {
  realm();
  const { user } = renderApp('/_realm/access');
  const form = within(await screen.findByRole('form', { name: 'Add a grant' }));
  const add = form.getByRole<HTMLButtonElement>('button', { name: 'Add grant' });
  await user.type(form.getByLabelText('Chamber paths'), '/prod/');
  assert.ok(add.disabled);
  await user.type(form.getByLabelText('GitHub organizations'), 'example-org');
  assert.ok(!add.disabled);
  // the admin role comes only from the config
  assert.deepEqual(
    within(form.getByLabelText('Role'))
      .getAllByRole('option')
      .map((o) => o.textContent),
    ['editor', 'viewer']
  );
});

test('a grant the server refuses says why, and keeps what was typed', async () => {
  const server = realm();
  server.on((call) =>
    call.path === '/v1/grants' && call.method === 'POST'
      ? failure(400, 'invalid grant: group "sso:eng" names no provider of this server')
      : undefined
  );
  const { user } = renderApp('/_realm/access');
  const form = within(await screen.findByRole('form', { name: 'Add a grant' }));
  await user.type(form.getByLabelText('Groups'), 'sso:eng');
  await user.click(form.getByRole('button', { name: 'Add grant' }));
  assert.ok(await form.findByText(/names no provider of this server/));
  assert.equal(form.getByLabelText<HTMLInputElement>('Groups').value, 'sso:eng');
});

test('a stored grant is removed only once the admin confirms', async () => {
  const server = realm();
  const confirm = vi.spyOn(window, 'confirm').mockReturnValue(false);
  const { user } = renderApp('/_realm/access');
  await screen.findByRole('table', { name: 'Grants' });

  await user.click(within(rows()[0]).getByRole('button', { name: 'Remove' }));
  assert.deepEqual(confirm.mock.calls, [['Remove the editor grant to dev@other.io, on /prod/?']]);
  assert.equal(server.sent('DELETE', '/v1/grants/g1').length, 0);

  confirm.mockReturnValue(true);
  await user.click(within(rows()[0]).getByRole('button', { name: 'Remove' }));
  await waitFor(() => assert.equal(rows().length, 2));
  assert.equal(server.sent('DELETE', '/v1/grants/g1').length, 1);
  await waitFor(() => assert.equal(newestEntry(), 'Removed the editor grant to dev@other.io, on /prod/'));
});

test('a server without a signing key lists the config’s grants, and says why it stores none', async () => {
  const server = realm();
  server.signed = false;
  renderApp('/_realm/access');
  assert.ok(await screen.findByText(/Stored grants need a signing key/));
  await waitFor(() => assert.equal(rows().length, 2));
  assert.ok(!screen.queryByRole('form', { name: 'Add a grant' }));
});

test('a server with no grants to list says so', async () => {
  const server = realm();
  server.storedGrants = [];
  server.configGrants = [];
  renderApp('/_realm/access');
  assert.ok(await screen.findByText('No grants yet.'));
});

test('a repair reads the grants again, since it may discard some', async () => {
  const server = realm();
  server.accessLogProblem = { reason: 'signature', seq: 1, message: 'entry 1 is not signed' };
  server.accessLog = [
    { seq: 1, time: '2026-01-01T00:00:00Z', actor: 'sam@example.com', kind: 'grantAdded', grant: stored },
  ];
  const { user } = renderApp('/_realm/access');
  await screen.findByRole('table', { name: 'Grants' });
  const reads = server.sent('GET', '/v1/grants').length;
  await user.click(await screen.findByRole('button', { name: 'Repair…' }));
  await user.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Repair' }));
  await waitFor(() => assert.ok(server.sent('GET', '/v1/grants').length > reads));
});
