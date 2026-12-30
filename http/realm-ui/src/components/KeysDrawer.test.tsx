import { test, vi } from 'vitest';
import assert from 'node:assert/strict';
import { useState } from 'react';
import { screen, waitFor, within } from '@testing-library/react';
import type { ApiKey } from '../models/response.ts';
import { defined } from '../test/defined.ts';
import { FakeRealm, failure, signedIn } from '../test/server.ts';
import { renderWithApp } from '../test/render.tsx';
import { KeysDrawer } from './KeysDrawer.tsx';

// API key management against a fake realm: listing keys, creating one, and revoking one.

const key = (fields: Partial<ApiKey> & Pick<ApiKey, 'id' | 'name' | 'access'>): ApiKey => ({
  path: '/',
  createdAt: '2026-01-01T00:00:00Z',
  createdBy: 'sam@example.com',
  ...fields,
});

/** A fake realm an admin is signed in to, with the given keys. */
const realm = (keys: ApiKey[] = []) => {
  const server = new FakeRealm().install();
  server.me = signedIn({ role: 'admin' });
  server.keys = keys;
  return server;
};

/** The drawer for /prod/, opened and closed with a button, as the user menu does. */
const Keys = ({ initiallyOpen = true }: { initiallyOpen?: boolean }) => {
  const [open, setOpen] = useState(initiallyOpen);
  return (
    <>
      <button onClick={() => setOpen(true)}>API keys</button>
      <KeysDrawer path="/prod/" open={open} onClose={() => setOpen(false)} />
    </>
  );
};

const renderKeys = () => renderWithApp(<Keys />, { me: signedIn({ role: 'admin' }) });

/** The key listed as name. */
const listedKey = (name: string) => defined(screen.getByText(name, { selector: 'span' }).closest('li'));

const createButton = () => screen.getByRole<HTMLButtonElement>('button', { name: 'Create key' });
const checkbox = (name: string) => screen.getByRole<HTMLInputElement>('checkbox', { name });

test('the drawer lists each key with its access, path, and what else it may do', async () => {
  realm([
    key({ id: 'k1', name: 'web', access: 'evaluate' }),
    key({ id: 'k2', name: 'importer', access: 'write', path: '/prod/', catalog: true, delegate: true }),
  ]);
  renderKeys();
  await screen.findByText('web', { selector: 'span' });

  const web = within(listedKey('web'));
  assert.ok(web.getByText('evaluate'));
  assert.ok(web.getByText('/'));
  assert.ok(!web.queryByText('labels catalog'));
  assert.ok(!web.queryByText('delegate'));
  assert.match(web.getByText(/^k1, created/).textContent ?? '', /by sam@example\.com$/);

  const importer = within(listedKey('importer'));
  assert.ok(importer.getByText('write'));
  assert.ok(importer.getByText('/prod/'));
  assert.ok(importer.getByText('labels catalog'));
  assert.equal(importer.getByTitle('May name the user it acts for').textContent, 'delegate');
});

test('the drawer says when there are no keys', async () => {
  realm();
  renderKeys();
  assert.ok(await screen.findByText('No API keys yet.'));
});

test('the drawer does not read keys until it is opened', async () => {
  const server = realm();
  const { user } = renderWithApp(<Keys initiallyOpen={false} />);
  assert.equal(server.sent('GET', '/v1/keys').length, 0);
  await user.click(screen.getByRole('button', { name: 'API keys' }));
  await screen.findByText('No API keys yet.');
  assert.equal(server.sent('GET', '/v1/keys').length, 1);
});

test('creating a read key scopes it to the chamber shown and shows its token', async () => {
  const server = realm();
  const { user } = renderKeys();
  await screen.findByText('No API keys yet.');
  assert.equal(screen.getByLabelText<HTMLSelectElement>('Access').value, 'read');
  assert.equal(screen.getByLabelText<HTMLInputElement>('Chamber path').value, '/prod/');
  assert.equal(createButton().disabled, true);

  await user.type(screen.getByLabelText('Name'), '  checkout-service  ');
  await user.click(createButton());

  const token = await screen.findByLabelText<HTMLInputElement>('New API key token');
  assert.equal(token.value, 'realm_k1_secret');
  assert.ok(screen.getByText("Created “checkout-service”. Copy the token now — it won't be shown again."));
  assert.deepEqual(server.sent('POST', '/v1/keys')[0].body, {
    name: 'checkout-service',
    access: 'read',
    path: '/prod/',
    catalog: false,
    delegate: false,
  });
  // the list is read again, and the form is ready for the next key
  assert.ok(await screen.findByText('checkout-service', { selector: 'span' }));
  assert.equal(screen.getByLabelText<HTMLInputElement>('Name').value, '');
  assert.equal(server.sent('GET', '/v1/keys').length, 2);
});

test('a name of only spaces cannot be submitted', async () => {
  realm();
  const { user } = renderKeys();
  await user.type(screen.getByLabelText('Name'), '   ');
  assert.equal(createButton().disabled, true);
});

test('an evaluate key may neither label the catalog nor name a user', async () => {
  const server = realm();
  const { user } = renderKeys();
  await user.selectOptions(screen.getByLabelText('Access'), 'evaluate');
  assert.ok(!screen.queryByRole('checkbox', { name: 'May label catalog values' }));
  assert.ok(!screen.queryByRole('checkbox', { name: 'May name the user it acts for' }));

  await user.clear(screen.getByLabelText('Chamber path'));
  await user.type(screen.getByLabelText('Chamber path'), '/prod/eu/');
  await user.type(screen.getByLabelText('Name'), 'storefront');
  await user.click(createButton());
  await screen.findByLabelText('New API key token');
  assert.deepEqual(server.sent('POST', '/v1/keys')[0].body, {
    name: 'storefront',
    access: 'evaluate',
    path: '/prod/eu/',
    catalog: false,
    delegate: false,
  });
});

test('a read key may label the catalog, but only a write key may name a user', async () => {
  realm();
  const { user } = renderKeys();
  assert.ok(checkbox('May label catalog values'));
  assert.ok(!screen.queryByRole('checkbox', { name: 'May name the user it acts for' }));
  await user.selectOptions(screen.getByLabelText('Access'), 'write');
  assert.ok(checkbox('May label catalog values'));
  assert.ok(
    screen.getByRole('checkbox', {
      name: 'May name the user it acts for',
      description: /realm records the name as the key's claim and doesn't verify it\./,
    })
  );
});

test('creating a write key that labels the catalog and names users asks for both', async () => {
  const server = realm();
  const { user } = renderKeys();
  await user.selectOptions(screen.getByLabelText('Access'), 'write');
  await user.click(checkbox('May label catalog values'));
  await user.click(checkbox('May name the user it acts for'));
  await user.type(screen.getByLabelText('Name'), 'importer');
  await user.click(createButton());

  await screen.findByLabelText('New API key token');
  assert.deepEqual(server.sent('POST', '/v1/keys')[0].body, {
    name: 'importer',
    access: 'write',
    path: '/prod/',
    catalog: true,
    delegate: true,
  });
  const importer = within(await waitFor(() => listedKey('importer')));
  assert.ok(importer.getByText('labels catalog'));
  assert.ok(importer.getByText('delegate'));
});

test('options checked for one access level are not sent for a level that cannot have them', async () => {
  const server = realm();
  const { user } = renderKeys();
  await user.selectOptions(screen.getByLabelText('Access'), 'write');
  await user.click(checkbox('May label catalog values'));
  await user.click(checkbox('May name the user it acts for'));
  await user.selectOptions(screen.getByLabelText('Access'), 'evaluate');
  await user.type(screen.getByLabelText('Name'), 'web');
  await user.click(createButton());

  await screen.findByLabelText('New API key token');
  assert.deepEqual(server.sent('POST', '/v1/keys')[0].body, {
    name: 'web',
    access: 'evaluate',
    path: '/prod/',
    catalog: false,
    delegate: false,
  });
});

test('a new key’s token is not shown again once dismissed', async () => {
  realm();
  const { user } = renderKeys();
  await user.type(screen.getByLabelText('Name'), 'web');
  await user.click(createButton());
  const created = defined((await screen.findByLabelText('New API key token')).closest('[role="alert"]'));
  await user.click(within(created as HTMLElement).getByRole('button', { name: 'Dismiss' }));
  assert.ok(!screen.queryByLabelText('New API key token'));
});

test('a new key’s token is not shown again once the drawer is closed', async () => {
  realm();
  const { user } = renderKeys();
  await user.type(screen.getByLabelText('Name'), 'web');
  await user.click(createButton());
  await screen.findByLabelText('New API key token');

  await user.click(screen.getByRole('button', { name: 'Close menu' }));
  await user.click(screen.getByRole('button', { name: 'API keys' }));
  await screen.findByText('web', { selector: 'span' });
  assert.ok(!screen.queryByLabelText('New API key token'));
});

test('creating a key shows why the server refused it', async () => {
  realm().on((call) =>
    call.method === 'POST' && call.path === '/v1/keys' ? failure(409, 'a key named web exists') : undefined
  );
  const { user } = renderKeys();
  await user.type(screen.getByLabelText('Name'), 'web');
  await user.click(createButton());
  assert.ok(await screen.findByText('a key named web exists'));
  assert.ok(!screen.queryByLabelText('New API key token'));
  // the name stays, to correct and try again
  assert.equal(screen.getByLabelText<HTMLInputElement>('Name').value, 'web');
});

test('a key is revoked only once the admin confirms', async () => {
  const server = realm([key({ id: 'k1', name: 'web', access: 'evaluate' })]);
  const confirm = vi.spyOn(window, 'confirm').mockReturnValue(false);
  const { user } = renderKeys();
  await screen.findByText('web', { selector: 'span' });

  await user.click(within(listedKey('web')).getByRole('button', { name: 'Revoke' }));
  assert.deepEqual(confirm.mock.calls, [['Revoke “web”? Anything using it will lose access.']]);
  assert.equal(server.sent('DELETE', '/v1/keys/k1').length, 0);

  confirm.mockReturnValue(true);
  await user.click(within(listedKey('web')).getByRole('button', { name: 'Revoke' }));
  assert.ok(await screen.findByText('No API keys yet.'));
  assert.equal(server.sent('DELETE', '/v1/keys/k1').length, 1);
});

test('revoking a key shows why the server refused it', async () => {
  realm([key({ id: 'k1', name: 'web', access: 'evaluate' })]).on((call) =>
    call.method === 'DELETE' ? failure(403, 'only admins may revoke keys') : undefined
  );
  vi.spyOn(window, 'confirm').mockReturnValue(true);
  const { user } = renderKeys();
  await screen.findByText('web', { selector: 'span' });
  await user.click(within(listedKey('web')).getByRole('button', { name: 'Revoke' }));
  assert.ok(await screen.findByText('only admins may revoke keys'));
  assert.ok(listedKey('web'));
});

test('the drawer shows why the keys could not be read', async () => {
  realm().on((call) =>
    call.method === 'GET' && call.path === '/v1/keys' ? failure(500, 'storage unavailable') : undefined
  );
  renderKeys();
  assert.ok(await screen.findByText('storage unavailable'));
  assert.ok(!screen.queryByText('No API keys yet.'));
});

test('the drawer is named by its title, and out of reach while closed', async () => {
  realm();
  const { user } = renderWithApp(<Keys initiallyOpen={false} />);
  // Closed, a drawer is only moved off-screen: inert keeps the keyboard and screen readers out of it.
  const drawer = screen.getByRole('dialog', { name: 'API keys' });
  assert.equal(drawer.hasAttribute('inert'), true);
  await user.click(screen.getByRole('button', { name: 'API keys' }));
  assert.equal(drawer.hasAttribute('inert'), false);
  await user.keyboard('{Escape}');
  assert.equal(drawer.hasAttribute('inert'), true);
});

test('creating an evaluate key with fixed attributes sends them and shows them in the list', async () => {
  const server = realm();
  const { user } = renderKeys();
  assert.ok(!screen.queryByRole('button', { name: 'Add attribute' }));

  await user.selectOptions(screen.getByLabelText('Access'), 'evaluate');
  await user.click(screen.getByRole('button', { name: 'Add attribute' }));
  await user.type(screen.getByLabelText('Attribute name 1'), 'tenantId');
  await user.type(screen.getByLabelText('Attribute value 1'), 't-42');
  await user.click(screen.getByRole('button', { name: 'Add attribute' }));
  await user.type(screen.getByLabelText('Attribute name 2'), 'locationId');
  await user.type(screen.getByLabelText('Attribute value 2'), 'loc-7');
  await user.type(screen.getByLabelText('Name'), 'tablet-loc-7');
  await user.click(createButton());

  await screen.findByLabelText('New API key token');
  assert.deepEqual(server.sent('POST', '/v1/keys')[0].body, {
    name: 'tablet-loc-7',
    access: 'evaluate',
    path: '/prod/',
    catalog: false,
    delegate: false,
    attributes: { tenantId: 't-42', locationId: 'loc-7' },
  });
  // fixed attribute inputs reset after creation, and the listed key shows them
  assert.ok(!screen.queryByLabelText('Attribute name 1'));
  const listed = within(await waitFor(() => listedKey('tablet-loc-7')));
  assert.ok(listed.getByText('tenantId=t-42'));
  assert.ok(listed.getByText('locationId=loc-7'));
});

test('fixed attributes entered for an evaluate key are not sent after switching to read', async () => {
  const server = realm();
  const { user } = renderKeys();
  await user.selectOptions(screen.getByLabelText('Access'), 'evaluate');
  await user.click(screen.getByRole('button', { name: 'Add attribute' }));
  await user.type(screen.getByLabelText('Attribute name 1'), 'tenantId');
  await user.type(screen.getByLabelText('Attribute value 1'), 't-42');
  await user.selectOptions(screen.getByLabelText('Access'), 'read');
  assert.ok(!screen.queryByRole('button', { name: 'Add attribute' }));
  await user.type(screen.getByLabelText('Name'), 'backend');
  await user.click(createButton());

  await screen.findByLabelText('New API key token');
  assert.deepEqual(server.sent('POST', '/v1/keys')[0].body, {
    name: 'backend',
    access: 'read',
    path: '/prod/',
    catalog: false,
    delegate: false,
  });
});
