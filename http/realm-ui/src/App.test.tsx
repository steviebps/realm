import { test } from 'vitest';
import assert from 'node:assert/strict';
import { screen, waitFor, within } from '@testing-library/react';
import { FakeRealm, failure, signedIn } from './test/server.ts';
import { renderApp } from './test/render.tsx';

// The app shell against a fake realm: who is signed in, the chamber path,
// the chambers around it, and creating one.

const flag = { type: 'boolean', value: false } as const;

test('the app shows the root chamber to a server without sign-in', async () => {
  new FakeRealm().seed({ '/': { rules: { beta: flag } } }).install();
  renderApp('/');
  assert.ok(await screen.findByText('beta'));
  assert.ok(screen.getByRole('heading', { level: 1, name: '/' }));
  assert.ok(screen.getByLabelText('Editing as'));
  assert.ok(!screen.queryByRole('button', { name: /Sign out/ }));
});

test('the app says when it cannot reach the server', async () => {
  new FakeRealm().on((call) => (call.path === '/v1/auth/me' ? failure(502, 'Bad Gateway') : undefined)).install();
  renderApp('/');
  assert.ok(await screen.findByText(/Could not reach the realm server: Bad Gateway/));
});

test('the app asks for sign-in when the server requires it, returning to the page opened', async () => {
  const server = new FakeRealm().install();
  server.me = { ...signedIn({ role: 'viewer' }), user: null };
  renderApp('/prod/');
  const link = await screen.findByRole('link', { name: 'Continue with Example' });
  assert.equal(link.getAttribute('href'), '/v1/auth/login/example?returnTo=%2Fui%2Fprod%2F');
  assert.equal(server.sent('GET', '/v1/chambers/prod/').length, 0);
});

test('the app shows the signed-in user and their role in this chamber', async () => {
  const server = new FakeRealm().seed({ '/': { rules: {} }, '/prod/': { rules: {} } }).install();
  server.me = signedIn({ role: 'viewer', paths: [{ path: '/prod/', role: 'editor' }] });
  const { user } = renderApp('/');
  assert.ok(await screen.findByText('Sam'));
  const role = screen.getByTitle(/^Your role in this chamber/);
  assert.equal(role.textContent, 'viewer');
  assert.equal(
    role.getAttribute('title'),
    'Your role in this chamber. Your roles: viewer of every chamber, editor of /prod/.'
  );
  // only admins manage keys
  assert.ok(!screen.queryByRole('button', { name: /API keys/ }));

  const nav = within(await screen.findByRole('navigation', { name: 'Chambers' }));
  await user.click(await nav.findByRole('link', { name: 'prod' }));
  await waitFor(() => assert.equal(screen.getByTitle(/^Your role in this chamber/).textContent, 'editor'));
});

test('an admin can open API keys', async () => {
  const server = new FakeRealm().seed({ '/': { rules: {} } }).install();
  server.me = signedIn({ role: 'admin' });
  const { user } = renderApp('/');
  assert.equal(server.sent('GET', '/v1/keys').length, 0);
  await user.click(await screen.findByRole('button', { name: /API keys/ }));
  await waitFor(() => assert.equal(server.sent('GET', '/v1/keys').length, 1));
});

test('signing out ends the session and shows sign-in', async () => {
  const server = new FakeRealm().seed({ '/': { rules: {} } }).install();
  server.me = signedIn({ role: 'editor' });
  const { user } = renderApp('/');
  await user.click(await screen.findByRole('button', { name: /Sign out/ }));
  assert.ok(await screen.findByRole('link', { name: 'Continue with Example' }));
  assert.equal(server.sent('POST', '/v1/auth/logout').length, 1);
});

test('a request refused for lack of a session shows sign-in', async () => {
  const server = new FakeRealm().seed({ '/': { rules: {} } }).install();
  server.me = signedIn({ role: 'editor' });
  // the session ends between reading who is signed in and reading the chamber
  server.on((call) => {
    if (!call.path.startsWith('/v1/chambers/')) return undefined;
    server.me = { ...server.me, user: null };
    return failure(401, 'unauthorized');
  });
  renderApp('/');
  assert.ok(await screen.findByRole('link', { name: 'Continue with Example' }));
  assert.ok(server.sent('GET', '/v1/auth/me').length >= 2);
});

test('the path heading links each parent chamber', async () => {
  new FakeRealm()
    .seed({ '/': { rules: {} }, '/prod/': { rules: {} }, '/prod/eu/': { rules: { beta: flag } } })
    .install();
  const { user } = renderApp('/prod/eu/');
  const heading = within(await screen.findByRole('navigation', { name: 'Chamber path' }));
  assert.equal(heading.getByRole('link', { name: 'All chambers' }).getAttribute('href'), '/ui');
  assert.equal(heading.getByText('eu').getAttribute('aria-current'), 'page');
  await screen.findByText('beta');

  await user.click(heading.getByRole('link', { name: 'prod' }));
  assert.equal(window.location.pathname, '/ui/prod');
  assert.ok(await screen.findByText('No flags in this chamber yet.', { exact: false }));
});

test('the chamber tree opens a chamber whose name must be encoded', async () => {
  const server = new FakeRealm().seed({ '/': { rules: {} }, '/a b?c/': { rules: { beta: flag } } }).install();
  const { user } = renderApp('/');
  const nav = within(await screen.findByRole('navigation', { name: 'Chambers' }));
  await user.click(await nav.findByRole('link', { name: 'a b?c' }));
  assert.ok(await screen.findByText('beta'));
  assert.equal(window.location.pathname, '/ui/a%20b%3Fc');
  assert.equal(server.sent('GET', '/v1/chambers/a b?c/').length > 0, true);
  assert.equal(within(screen.getByRole('navigation', { name: 'Chamber path' })).getByText('a b?c').tagName, 'SPAN');
});

test('creating a child chamber saves it and opens it', async () => {
  const server = new FakeRealm().seed({ '/': { rules: {} }, '/prod/': { rules: {} } }).install();
  const { user } = renderApp('/prod/');
  await user.type(await screen.findByLabelText('Editing as'), 'sam');
  await user.click(screen.getByRole('button', { name: 'New chamber' }));
  await user.type(screen.getByLabelText('New chamber in /prod/'), 'eu');
  await user.click(screen.getByRole('button', { name: 'Create' }));

  await waitFor(() => assert.equal(window.location.pathname, '/ui/prod/eu'));
  const [created] = server.sent('POST', '/v1/chambers/prod/eu/');
  assert.deepEqual(created.body, { rules: {} });
  assert.equal(created.headers['if-none-match'], '*');
  assert.equal(created.headers['x-realm-actor'], 'sam');
  assert.equal(localStorage.getItem('realm.actor'), 'sam');
  assert.ok(await screen.findByText('No flags in this chamber yet.', { exact: false }));
});

test('cancelling a new chamber creates none', async () => {
  const server = new FakeRealm().seed({ '/': { rules: {} } }).install();
  const { user } = renderApp('/');
  await user.click(await screen.findByRole('button', { name: 'New chamber' }));
  await user.type(screen.getByLabelText('New chamber in /'), 'prod');
  await user.click(screen.getByRole('button', { name: 'Cancel' }));
  await user.click(screen.getByRole('button', { name: 'New chamber' }));
  assert.equal(screen.getByLabelText<HTMLInputElement>('New chamber in /').value, '');
  assert.equal(server.sent('POST', '/v1/chambers/prod/').length, 0);
});

test('on a small screen, a button opens the chambers, and opening one closes them', async () => {
  new FakeRealm().seed({ '/': { rules: {} }, '/prod/': { rules: {} } }).install();
  const { user } = renderApp('/');
  const toggle = await screen.findByRole('button', { name: 'Chambers' });
  assert.equal(toggle.getAttribute('aria-expanded'), 'false');
  await user.click(toggle);
  assert.equal(toggle.getAttribute('aria-expanded'), 'true');
  await user.click(await screen.findByRole('link', { name: 'prod' }));
  await waitFor(() => assert.equal(window.location.pathname, '/ui/prod'));
  assert.equal(toggle.getAttribute('aria-expanded'), 'false');
});

test('creating a chamber that exists says so', async () => {
  new FakeRealm().seed({ '/': { rules: {} }, '/prod/': { rules: {} } }).install();
  const { user } = renderApp('/');
  await user.click(await screen.findByRole('button', { name: 'New chamber' }));
  await user.type(screen.getByLabelText('New chamber in /'), 'prod');
  await user.click(screen.getByRole('button', { name: 'Create' }));
  assert.ok(await screen.findByText('This chamber was changed by someone else since you opened it.'));
  assert.equal(window.location.pathname, '/ui/');
});

test('an editor of a path beneath may create chambers only there', async () => {
  const server = new FakeRealm().seed({ '/': { rules: {} }, '/prod/': { rules: {} } }).install();
  server.me = signedIn({ role: 'viewer', paths: [{ path: '/prod/eu/', role: 'editor' }] });
  const { user } = renderApp('/prod/');
  await user.click(await screen.findByRole('button', { name: 'New chamber' }));
  const input = screen.getByLabelText('New chamber in /prod/');
  assert.equal(input.getAttribute('placeholder'), 'eu');
  assert.match(
    screen.getByText(/You can create chambers only at or beneath/).textContent ?? '',
    /beneath \/prod\/eu\/\.$/
  );

  await user.type(input, 'us');
  assert.equal(screen.getByRole<HTMLButtonElement>('button', { name: 'Create' }).disabled, true);
  await user.clear(input);
  await user.type(input, 'eu');
  assert.equal(screen.getByRole<HTMLButtonElement>('button', { name: 'Create' }).disabled, false);
});

test('a viewer is offered no chamber to create', async () => {
  const server = new FakeRealm().seed({ '/': { rules: { beta: flag } } }).install();
  server.me = signedIn({ role: 'viewer' });
  renderApp('/');
  await screen.findByText('beta');
  assert.ok(!screen.queryByRole('button', { name: 'New chamber' }));
});

test('the app says when it cannot list the child chambers', async () => {
  new FakeRealm()
    .seed({ '/': { rules: {} } })
    .on((call) => (call.query.get('list') === 'true' ? failure(500, 'storage unavailable') : undefined))
    .install();
  renderApp('/');
  assert.ok(await screen.findByText('Could not list the chambers below /: storage unavailable'));
});

test('a chamber the user may not read is explained once, not as a failure to list', async () => {
  const server = new FakeRealm()
    .seed({ '/': { rules: {} }, '/prod/': { rules: {} } })
    .on((call) => (call.path.startsWith('/v1/chambers/prod/') ? failure(403, 'forbidden') : undefined))
    .install();
  server.me = signedIn({ role: 'none', paths: [{ path: '/dev/', role: 'viewer' }] });
  renderApp('/prod/');
  assert.ok(await screen.findByText(/You don.t have access to/));
  assert.equal(screen.getByRole('link', { name: '/dev/' }).getAttribute('href'), '/ui/dev');
  assert.ok(!screen.queryByText(/Could not list/));
});
