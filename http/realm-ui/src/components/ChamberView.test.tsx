import { test } from 'vitest';
import assert from 'node:assert/strict';
import { screen, waitFor, within } from '@testing-library/react';
import type { Flag, Lineage } from '../models/response.ts';
import { FakeRealm, failure, reply, signedIn } from '../test/server.ts';
import { renderWithApp } from '../test/render.tsx';
import { ChamberView } from './ChamberView.tsx';

// A chamber's page against a fake realm: its flags, adding, editing,
// deleting, and pausing them, reviewing and saving each change (and saving
// it again after someone else's), restoring history, and what viewers see.

const off: Flag = { type: 'boolean', value: false };
const targeted: Flag = {
  type: 'boolean',
  value: false,
  targeting: [{ clauses: [{ attribute: 'tenantId', op: 'in', values: ['t1'] }], value: true }],
};

/** Renders the chamber at /prod/ against server, once its flags have loaded. */
const renderProd = async (server: FakeRealm, me = server.me) => {
  const view = renderWithApp(<ChamberView path="/prod/" />, { me, url: '/prod/' });
  await screen.findByRole('heading', { name: /^Flags/ });
  return view;
};

/** The change awaiting confirmation, once the review shows it. */
const review = async (title: string) => {
  const dialog = await screen.findByRole('dialog', { name: title });
  return within(dialog);
};

/** The editor's switch for a boolean flag's default. */
const defaultSwitch = () => screen.findByRole('switch', { name: 'Default (when no rule applies)' });

/** The chamber's history, once its drawer is open. */
const historyDrawer = async () => within(await screen.findByRole('dialog', { name: 'Change history' }));

/**
 * The button that opens a flag row's details. Its name ends in a visually hidden " details", whose space jsdom's
 * accessible-name computation drops.
 */
const details = (name: string) => screen.findByRole('button', { name: new RegExp(`^${name} ?details$`) });

/** The body of the only chamber write sent to path. */
const saved = (server: FakeRealm, path = '/v1/chambers/prod/') => {
  const writes = server.sent('POST', path);
  assert.equal(writes.length, 1, `one write to ${path}`);
  return writes[0];
};

test('the page lists the chamber’s own flags', async () => {
  const server = new FakeRealm().seed({ '/': { rules: {} }, '/prod/': { rules: { beta: off, gamma: off } } }).install();
  await renderProd(server);
  assert.ok(screen.getByRole('heading', { name: 'Flags 2' }));
  assert.ok(screen.getByText('beta'));
  assert.ok(screen.getByText('gamma'));
});

test('the page says when there is no chamber at the path', async () => {
  new FakeRealm().seed({ '/': { rules: {} } }).install();
  renderWithApp(<ChamberView path="/prod/" />);
  assert.ok(
    await screen.findByText('There is no chamber at this path yet. Use “New child chamber” to create one beneath it.')
  );
});

test('the page shows a failure to load the chamber', async () => {
  new FakeRealm()
    .on((call) => (call.path === '/v1/chambers/prod/' ? failure(500, 'storage unavailable') : undefined))
    .install();
  renderWithApp(<ChamberView path="/prod/" />);
  assert.ok(await screen.findByText('storage unavailable'));
});

test('a viewer sees flags but no way to change them', async () => {
  const server = new FakeRealm()
    .seed({ '/': { rules: { shared: off } }, '/prod/': { rules: { beta: targeted } } })
    .install();
  const { user } = await renderProd(server, signedIn({ role: 'viewer' }));
  assert.ok(screen.getByText('beta'));
  for (const name of ['Edit beta', 'Delete beta', 'Pause targeting for beta']) {
    assert.ok(!screen.queryByRole('button', { name }), name);
  }
  assert.ok(!screen.queryByLabelText('New flag'));
  await user.click(await details('shared'));
  assert.ok(screen.getByRole('link', { name: 'Open /' }));
  assert.ok(!screen.queryByRole('button', { name: /Override in this chamber/ }));
});

test('adding a flag reviews it and saves it against the chamber loaded', async () => {
  const server = new FakeRealm().seed({ '/': { rules: {} }, '/prod/': { rules: { beta: off } } }).install();
  const etag = server.etagOf('/prod/');
  const { user } = await renderProd(server);

  await user.type(screen.getByLabelText('New flag'), 'greeting');
  await user.selectOptions(screen.getByLabelText('Type'), 'string');
  await user.click(screen.getByRole('button', { name: 'Add flag' }));
  await user.type(await screen.findByLabelText('Default (when no rule applies)'), 'hello');
  await user.click(screen.getByRole('button', { name: 'Review changes' }));

  const change = await review('Add greeting');
  assert.ok(change.getByText('added'));
  await user.click(change.getByRole('button', { name: 'Confirm and save' }));

  await waitFor(() => assert.ok(!screen.queryByRole('dialog', { name: 'Add greeting' })));
  const write = saved(server);
  assert.equal(write.headers['if-match'], etag);
  assert.deepEqual(write.body, { rules: { beta: off, greeting: { type: 'string', value: 'hello' } } });
  assert.ok(await screen.findByRole('heading', { name: 'Flags 2' }));
  assert.ok(screen.getByText('greeting'));
});

test('a flag cannot be added twice, nor where a parent seals it', async () => {
  const server = new FakeRealm()
    .seed({
      '/': { rules: { shared: off, locked: { ...off, sealed: true } } },
      '/prod/': { rules: { beta: off } },
    })
    .install();
  const { user } = await renderProd(server);
  const name = screen.getByLabelText('New flag');
  const add = screen.getByRole<HTMLButtonElement>('button', { name: 'Add flag' });
  assert.equal(add.disabled, true, 'no name');

  await user.type(name, 'beta');
  assert.equal(add.disabled, true, 'beta exists');

  await user.clear(name);
  await user.type(name, 'shared');
  assert.equal(add.disabled, false);
  assert.equal(
    screen.getByText(/is inherited from/).textContent,
    'shared is inherited from / (boolean). Adding it here overrides that definition.'
  );

  await user.clear(name);
  await user.type(name, 'locked');
  assert.equal(add.disabled, true);
  assert.equal(
    screen.getByText(/is sealed by/).textContent,
    'locked is sealed by /, so chambers below it can’t define it.'
  );
});

test('editing a flag saves the new definition', async () => {
  const server = new FakeRealm().seed({ '/': { rules: {} }, '/prod/': { rules: { beta: off } } }).install();
  const { user } = await renderProd(server);
  await user.click(screen.getByRole('button', { name: 'Edit beta' }));
  await user.click(await defaultSwitch());
  await user.click(screen.getByRole('button', { name: 'Review changes' }));
  const change = await review('Update beta');
  assert.ok(change.getByText('changed'));
  await user.click(change.getByRole('button', { name: 'Confirm and save' }));
  await waitFor(() => assert.deepEqual(saved(server).body, { rules: { beta: { type: 'boolean', value: true } } }));
});

test('deleting a flag saves the chamber without it', async () => {
  const server = new FakeRealm().seed({ '/': { rules: {} }, '/prod/': { rules: { beta: off } } }).install();
  const { user } = await renderProd(server);
  await user.click(screen.getByRole('button', { name: 'Delete beta' }));
  const change = await review('Delete beta');
  assert.ok(change.getByText('removed'));
  await user.click(change.getByRole('button', { name: 'Confirm and save' }));
  assert.ok(await screen.findByText(/No flags in this chamber yet/));
  assert.deepEqual(saved(server).body, { rules: {} });
});

test('pausing targeting keeps the rules but stops applying them', async () => {
  const server = new FakeRealm().seed({ '/': { rules: {} }, '/prod/': { rules: { beta: targeted } } }).install();
  const { user } = await renderProd(server);
  await user.click(screen.getByRole('button', { name: 'Pause targeting for beta' }));
  await user.click((await review('Pause targeting for beta')).getByRole('button', { name: 'Confirm and save' }));
  assert.ok(await screen.findByRole('button', { name: 'Resume targeting for beta' }));
  const { targeting, ...rest } = targeted;
  assert.deepEqual(saved(server).body, { rules: { beta: { ...rest, pausedTargeting: targeting } } });
});

test('cancelling a review returns to the editor with the draft', async () => {
  const server = new FakeRealm().seed({ '/': { rules: {} }, '/prod/': { rules: { beta: off } } }).install();
  const { user } = await renderProd(server);
  await user.click(screen.getByRole('button', { name: 'Edit beta' }));
  await user.click(await defaultSwitch());
  await user.click(screen.getByRole('button', { name: 'Review changes' }));
  await user.click((await review('Update beta')).getByRole('button', { name: 'Cancel' }));

  assert.equal((await defaultSwitch()).getAttribute('aria-checked'), 'true');
  assert.equal(server.sent('POST', '/v1/chambers/prod/').length, 0);
});

test('a save the server refuses shows why, and saves nothing', async () => {
  const server = new FakeRealm()
    .seed({ '/': { rules: {} }, '/prod/': { rules: { beta: off } } })
    .on((call) => (call.method === 'POST' ? failure(400, 'beta: the value breaks the constraints') : undefined))
    .install();
  const { user } = await renderProd(server);
  await user.click(screen.getByRole('button', { name: 'Delete beta' }));
  const change = await review('Delete beta');
  await user.click(change.getByRole('button', { name: 'Confirm and save' }));
  assert.ok(await change.findByText('beta: the value breaks the constraints'));
  assert.equal(server.chambers.get('/prod/')?.rules?.beta?.value, false);
});

test('a change made after someone else’s is re-applied to theirs for another review', async () => {
  const server = new FakeRealm().seed({ '/': { rules: {} }, '/prod/': { rules: { beta: off } } }).install();
  const { user } = await renderProd(server);
  const loaded = server.etagOf('/prod/');
  // someone else adds a flag after the page loaded
  server.seed({ '/prod/': { rules: { beta: off, theirs: off } } });
  const theirs = server.etagOf('/prod/');

  await user.click(screen.getByRole('button', { name: 'Delete beta' }));
  const change = await review('Delete beta');
  await user.click(change.getByRole('button', { name: 'Confirm and save' }));
  assert.ok(await change.findByText(/Someone else changed this chamber while you were editing/));
  assert.ok(!change.queryByText(/saving replaces what they did/));

  await user.click(change.getByRole('button', { name: 'Confirm and save' }));
  await waitFor(() => assert.deepEqual(server.chambers.get('/prod/'), { rules: { theirs: off } }));
  // refused against the chamber loaded, then saved against theirs
  assert.deepEqual(
    server.sent('POST', '/v1/chambers/prod/').map((w) => w.headers['if-match']),
    [loaded, theirs]
  );
});

test('re-applying a change names the flags it would overwrite', async () => {
  const server = new FakeRealm().seed({ '/': { rules: {} }, '/prod/': { rules: { beta: off } } }).install();
  const { user } = await renderProd(server);
  // someone else turns beta on; deleting it would discard that
  server.seed({ '/prod/': { rules: { beta: { type: 'boolean', value: true } } } });

  await user.click(screen.getByRole('button', { name: 'Delete beta' }));
  const change = await review('Delete beta');
  await user.click(change.getByRole('button', { name: 'Confirm and save' }));
  const warning = await change.findByText(/Someone else changed this chamber/);
  assert.match(
    warning.textContent ?? '',
    /They also changed a flag you are changing, and saving replaces what they did to it: beta\./
  );
});

test('saving removes the flags the stored chamber writes as null, and says what is served instead', async () => {
  const server = new FakeRealm()
    .seed({ '/': { rules: { beta: off } }, '/prod/': { rules: { beta: null, gamma: off } } })
    .install();
  const { user } = await renderProd(server);
  assert.ok(screen.getByRole('heading', { name: 'Flags 1' }));

  await user.click(screen.getByRole('button', { name: 'Delete gamma' }));
  const change = await review('Delete gamma');
  assert.ok(change.getByText(/Written as null: serves nothing here, hiding \/'s definition/));
  await user.click(change.getByRole('button', { name: 'Confirm and save' }));
  await waitFor(() => assert.deepEqual(saved(server).body, { rules: {} }));
});

test('a flag a parent sealed after it was defined here cannot be edited, only deleted', async () => {
  const server = new FakeRealm()
    .seed({ '/': { rules: { locked: { ...off, sealed: true } } }, '/prod/': { rules: { locked: targeted } } })
    .install();
  await renderProd(server);
  assert.ok(!screen.queryByRole('button', { name: 'Edit locked' }));
  assert.ok(!screen.queryByRole('button', { name: 'Pause targeting for locked' }));
  assert.ok(screen.getByRole('button', { name: 'Delete locked' }));
});

test('overriding an inherited flag starts from the parent’s definition', async () => {
  const shared: Flag = { type: 'string', value: 'blue', description: 'the theme' };
  const server = new FakeRealm().seed({ '/': { rules: { shared } }, '/prod/': { rules: {} } }).install();
  const { user } = await renderProd(server);
  await user.click(await details('shared'));
  await user.click(screen.getByRole('button', { name: /Override in this chamber/ }));
  assert.equal((await screen.findByLabelText<HTMLInputElement>('Default (when no rule applies)')).value, 'blue');
  await user.click(screen.getByRole('button', { name: 'Review changes' }));
  await user.click((await review('Add shared')).getByRole('button', { name: 'Confirm and save' }));
  // the description stays with the parent's definition
  await waitFor(() => assert.deepEqual(saved(server).body, { rules: { shared: { type: 'string', value: 'blue' } } }));
});

test('the lifecycle filter shows the flags of one lifecycle', async () => {
  const server = new FakeRealm()
    .seed({
      '/': { rules: {} },
      '/prod/': {
        rules: { a: { ...off, lifecycle: 'temporary' }, b: { ...off, lifecycle: 'permanent' }, c: off },
      },
    })
    .install();
  const { user } = await renderProd(server);
  const filter = screen.getByLabelText('Show flags by lifecycle');
  await user.selectOptions(filter, 'temporary');
  assert.ok(screen.getByRole('heading', { name: 'Flags 1 of 3' }));
  assert.ok(!screen.queryByText('b'));
  await user.selectOptions(filter, 'unset');
  assert.ok(screen.getByText('c'));
  assert.ok(!screen.queryByText('a'));
});

test('the page warns when clients cannot load the chamber', async () => {
  const broken: Lineage = {
    inheritable: true,
    layers: [
      { path: '/prod/', status: 'ok', rules: { beta: off } },
      { path: '/', status: 'invalid', error: 'unknown field "rule"' },
    ],
    sources: null,
    error: 'chamber / cannot be parsed',
  };
  const server = new FakeRealm()
    .seed({ '/prod/': { rules: { beta: off } } })
    .on((call) => (call.query.get('inherit') === 'layers' ? reply(200, broken, { ETag: '"9"' }) : undefined))
    .install();
  await renderProd(server);
  assert.ok(screen.getByText(/Clients can’t load this chamber\./));
  assert.ok(screen.getByText(/chamber \/ cannot be parsed/));
});

test('restoring a revision from history saves the chamber as it was', async () => {
  const server = new FakeRealm()
    .seed({ '/': { rules: {} }, '/prod/': { rules: { beta: off } } })
    .seed({ '/prod/': { rules: { gamma: off } } })
    .install();
  const [first] = server.history.get('/prod/')!;
  const { user } = await renderProd(server);

  await user.click(screen.getByRole('button', { name: 'History' }));
  const history = await historyDrawer();
  assert.ok(await history.findByText(/\(current\)/));
  const restore = history.getAllByRole('button', { name: 'Restore…' });
  assert.equal(restore.length, 1, 'only the earlier revision');
  await user.click(restore[0]);

  const change = await review(`Restore revision #${first.revision}`);
  await user.click(change.getByRole('button', { name: 'Confirm and save' }));
  await waitFor(() => assert.deepEqual(saved(server).body, { rules: { beta: off } }));
});

test('a revision that cannot be loaded says why', async () => {
  const server = new FakeRealm()
    .seed({ '/': { rules: {} }, '/prod/': { rules: { beta: off } } })
    .seed({ '/prod/': { rules: {} } })
    .on((call) => (call.query.has('revision') ? failure(500, 'storage unavailable') : undefined))
    .install();
  const [first] = server.history.get('/prod/')!;
  const { user } = await renderProd(server);
  await user.click(screen.getByRole('button', { name: 'History' }));
  const history = await historyDrawer();
  await user.click(await history.findByRole('button', { name: 'Restore…' }));
  assert.equal(
    (await history.findByRole('alert')).textContent,
    `Could not load revision #${first.revision}: storage unavailable`
  );
});
