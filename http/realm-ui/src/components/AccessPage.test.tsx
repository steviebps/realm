import { test } from 'vitest';
import assert from 'node:assert/strict';
import { screen, waitFor, within } from '@testing-library/react';
import type { AccessLogEntry, ApiKey } from '../models/response.ts';
import { FakeRealm, failure, signedIn } from '../test/server.ts';
import { renderApp } from '../test/render.tsx';

// The Access page against a fake realm: the access log, a page at a time, a log that failed its checks and its
// repair, and the banner that tells admins about it everywhere else.

const key = (fields: Partial<ApiKey> & Pick<ApiKey, 'id' | 'name' | 'access'>): ApiKey => ({
  path: '/',
  createdAt: '2026-01-01T00:00:00Z',
  createdBy: 'sam@example.com',
  ...fields,
});

const web = key({ id: 'k1', name: 'web', access: 'evaluate' });

/** A log with one entry of each kind a healthy server writes, oldest first. */
const log: AccessLogEntry[] = [
  {
    seq: 1,
    time: '2026-01-01T00:00:00Z',
    actor: 'realm',
    kind: 'checkpoint',
    reason: 'imported',
    state: { keys: { k1: web } },
  },
  {
    seq: 2,
    time: '2026-01-01T00:01:00Z',
    actor: 'config',
    kind: 'configLoaded',
    signedBy: 'aaaa1111bbbb2222',
    config: {
      access: {
        admins: [{ emails: ['sam@example.com'] }],
        editors: [{ groups: ['example:eng'], paths: ['/prod/'] }],
      },
      providers: [{ name: 'example', type: 'oidc', issuer: 'https://id.example.com', groupsClaim: 'groups' }],
      adminKey: 'cccc3333dddd4444',
      signingKey: 'aaaa1111bbbb2222',
    },
  },
  {
    seq: 3,
    time: '2026-01-01T00:02:00Z',
    actor: 'sam@example.com',
    kind: 'keyCreated',
    signedBy: 'aaaa1111bbbb2222',
    key: key({ id: 'k2', name: 'ci', access: 'write', path: '/prod/', delegate: true }),
  },
  {
    seq: 4,
    time: '2026-01-01T00:03:00Z',
    actor: 'sam@example.com',
    kind: 'keyRevoked',
    signedBy: 'aaaa1111bbbb2222',
    key: web,
  },
];

/** A fake realm an admin is signed in to, with the log given. */
const realm = (entries: AccessLogEntry[] = log) => {
  const server = new FakeRealm().seed({ '/': { rules: {} } }).install();
  server.me = signedIn({ role: 'admin' });
  server.accessLog = entries;
  return server;
};

/** The log's rows, newest first, without the header row. */
const rows = () =>
  within(screen.getByRole('table', { name: 'Access log' }))
    .getAllByRole('row')
    .slice(1);

/** The row of the entry numbered seq. */
const rowOf = (seq: number) => {
  const found = rows().find((r) => within(r).queryByText(`#${seq}`));
  assert.ok(found, `no row for entry #${seq}`);
  return found;
};

const row = (seq: number) => within(rowOf(seq));

test('an admin opens the Access page from the user menu', async () => {
  realm();
  const { user } = renderApp('/');
  await user.click(await screen.findByRole('link', { name: 'Access' }));
  assert.ok(await screen.findByRole('heading', { level: 1, name: 'Access' }));
  await screen.findByRole('table', { name: 'Access log' });
  assert.equal(window.location.pathname, '/ui/_realm/access');
});

test('the page lists each entry, newest first, with who changed what, and when', async () => {
  realm();
  renderApp('/_realm/access');
  await screen.findByRole('table', { name: 'Access log' });
  assert.deepEqual(
    rows().map((r) => within(r).getByText(/^#\d+$/).textContent),
    ['#4', '#3', '#2', '#1']
  );

  const revoked = row(4);
  assert.ok(revoked.getByText('Revoked API key “web”'));
  assert.ok(revoked.getByText('sam@example.com'));
  assert.equal(revoked.getByTitle('Signed with key aaaa1111bbbb2222').textContent, 'signed');
  assert.equal(rowOf(4).querySelector('time')?.getAttribute('datetime'), '2026-01-01T00:03:00Z');

  const created = row(3);
  assert.ok(created.getByText('Created API key “ci”'));
  assert.ok(created.getByText('write'));
  assert.ok(created.getByText('/prod/'));
  assert.ok(created.getByText('delegate'));

  const loaded = row(2);
  assert.ok(loaded.getByText('Loaded a config with new access settings'));
  assert.ok(loaded.getByText('config'));
  const settings = loaded.getByText('Access settings').closest('details')!;
  assert.match(settings.textContent ?? '', /Admins\s*sam@example\.com, on every chamber/);
  assert.match(settings.textContent ?? '', /Editors\s*group example:eng, on \/prod\//);
  assert.match(settings.textContent ?? '', /example \(oidc\), issuer https:\/\/id\.example\.com, groups claim groups/);
  assert.match(settings.textContent ?? '', /Admin key\s*cccc3333dddd4444/);
  assert.match(settings.textContent ?? '', /Signing key\s*aaaa1111bbbb2222/);

  const imported = row(1);
  assert.ok(imported.getByText('Imported 1 API key kept before the access log'));
  assert.ok(imported.getByText('unsigned'));

  assert.match(
    screen.getByText(/^Newest entry/).textContent ?? '',
    /^Newest entry this server applied: #4, hash hash-4$/
  );
  // a healthy log needs no repair, and a signed one no warning
  assert.ok(!screen.queryByRole('button', { name: /Repair/ }));
  assert.ok(!screen.queryByText(/does not sign the access log/));
});

test('older entries load a page at a time', async () => {
  const entries: AccessLogEntry[] = Array.from({ length: 60 }, (_, i) => ({
    seq: i + 1,
    time: '2026-01-01T00:00:00Z',
    actor: 'sam@example.com',
    kind: 'keyCreated',
    signedBy: 'aaaa1111bbbb2222',
    key: key({ id: `k${i + 1}`, name: `key ${i + 1}`, access: 'read' }),
  }));
  const server = realm(entries);
  const { user } = renderApp('/_realm/access');
  await screen.findByRole('table', { name: 'Access log' });
  assert.equal(rows().length, 50);

  await user.click(screen.getByRole('button', { name: 'Older entries' }));
  await waitFor(() => assert.equal(rows().length, 60));
  const reads = server.sent('GET', '/v1/access');
  assert.equal(reads[reads.length - 1].query.get('before'), '11');
  assert.ok(row(1).getByText('Created API key “key 1”'));
  // the first entry is shown: there is nothing older
  assert.ok(!screen.queryByRole('button', { name: 'Older entries' }));
});

test('a log that failed its checks shows why, marks what is ignored, and an admin can repair it', async () => {
  const server = realm();
  server.accessLogProblem = {
    reason: 'signature',
    seq: 3,
    message: 'entry 3 is not signed',
  };
  const { user } = renderApp('/_realm/access');
  const alert = await screen.findByRole('alert');
  assert.match(alert.textContent ?? '', /The access log failed its checks/);
  assert.match(alert.textContent ?? '', /entry 3 is not signed/);
  // the banner the rest of the app shows is not repeated here
  assert.equal(screen.getAllByText(/The access log failed its checks/).length, 1);
  assert.ok(row(4).getByText('ignored'));
  assert.ok(row(3).getByText('ignored'));
  assert.ok(!row(2).queryByText('ignored'));

  await user.click(within(alert).getByRole('button', { name: 'Repair…' }));
  const dialog = within(await screen.findByRole('dialog', { name: 'Repair the access log?' }));
  assert.match(
    dialog.getByText(/^Repairing writes/).textContent ?? '',
    /discards entry 3 and every entry after it.*keys they revoked can be used again/
  );
  await user.click(dialog.getByRole('button', { name: 'Repair' }));

  await waitFor(() => assert.equal(server.sent('POST', '/v1/access/repair').length, 1));
  assert.ok(await screen.findByText('Repaired the log, discarding entries 3, 4'));
  await waitFor(() => assert.ok(!screen.queryByRole('alert')));
  assert.ok(!screen.queryByRole('dialog', { name: 'Repair the access log?' }));
});

test('a rollback is not repaired from the page', async () => {
  const server = realm();
  server.accessLogProblem = {
    reason: 'rollback',
    seq: 4,
    message: 'storage holds an older access log than this server read: restart every server',
  };
  renderApp('/_realm/access');
  const alert = await screen.findByRole('alert');
  assert.match(alert.textContent ?? '', /restart every server/);
  assert.ok(!within(alert).queryByRole('button', { name: /Repair/ }));
  assert.ok(!row(4).queryByText('ignored'));
});

test('a server that does not sign its access log says so', async () => {
  const server = realm();
  server.signed = false;
  renderApp('/_realm/access');
  assert.ok(await screen.findByText(/This server does not sign the access log/));
});

test('the user menu offers the Access page to admins only', async () => {
  const server = realm();
  server.me = signedIn({ role: 'editor' });
  renderApp('/');
  await screen.findByText('Sam');
  assert.ok(!screen.queryByRole('link', { name: 'Access' }));
});

test('anyone else who opens the Access page is told only admins see it', async () => {
  const server = realm();
  server.me = signedIn({ role: 'editor' });
  renderApp('/_realm/access');
  assert.ok(await screen.findByText('Only administrators can see the access log.'));
  assert.equal(server.sent('GET', '/v1/access').length, 0);
});

test('admins see a banner on every page while the access log fails its checks', async () => {
  const server = realm();
  server.accessLogProblem = { reason: 'chain', seq: 2, message: 'entry 2 is missing' };
  const { user } = renderApp('/');
  const banner = await screen.findByRole('alert');
  assert.match(banner.textContent ?? '', /The access log failed its checks: entry 2 is missing/);
  await user.click(within(banner).getByRole('link', { name: 'Open the Access page' }));
  assert.ok(await screen.findByRole('heading', { level: 1, name: 'Access' }));
});

test('a key created from the Access page shows in the log at once', async () => {
  realm();
  const { user } = renderApp('/_realm/access');
  await screen.findByRole('table', { name: 'Access log' });
  await user.click(screen.getByRole('button', { name: /API keys/ }));
  await user.type(screen.getByLabelText('Name'), 'deploys');
  await user.click(screen.getByRole('button', { name: 'Create key' }));
  assert.ok(await screen.findByText('Created API key “deploys”'));
  assert.equal(rows()[0], rowOf(5));
});

test('a key change refused because the log fails its checks brings up the banner', async () => {
  const server = realm();
  const { user } = renderApp('/');
  await user.click(await screen.findByRole('button', { name: /API keys/ }));
  // the log fails its checks after the page loaded
  server.accessLogProblem = { reason: 'chain', seq: 3, message: 'entry 3 is missing' };
  await user.type(screen.getByLabelText('Name'), 'deploys');
  await user.click(screen.getByRole('button', { name: 'Create key' }));
  assert.ok(await screen.findByText('The access log failed its checks:'));
});

test('a repair that fails says why, and keeps the dialog open', async () => {
  const server = realm();
  server.accessLogProblem = { reason: 'signature', seq: 3, message: 'entry 3 is not signed' };
  server.on((call) =>
    call.path === '/v1/access/repair'
      ? failure(409, 'the access log passes its checks: there is nothing to repair')
      : undefined
  );
  const { user } = renderApp('/_realm/access');
  await user.click(await screen.findByRole('button', { name: 'Repair…' }));
  const dialog = within(await screen.findByRole('dialog', { name: 'Repair the access log?' }));
  await user.click(dialog.getByRole('button', { name: 'Repair' }));
  assert.ok(await dialog.findByText(/there is nothing to repair/));
  assert.ok(screen.getByRole('dialog', { name: 'Repair the access log?' }));
});
