import { test, vi } from 'vitest';
import assert from 'node:assert/strict';
import { screen, waitFor, within } from '@testing-library/react';
import type { Flag, Lineage } from '../models/response.ts';
import { renderWithApp } from '../test/render.tsx';
import { provenance } from '../utils/provenance.ts';
import { InheritedSection } from './InheritedSection.tsx';

// The flags a chamber inherits, grouped by the parent chamber that serves each, and why each other parent serves
// nothing (built from a lineage, as ChamberView builds it).

const off: Flag = { type: 'boolean', value: false };
const on: Flag = { type: 'boolean', value: true };

type Options = {
  onOverride?: (name: string, flag: Flag) => void;
  loadError?: Error | null;
  onRetry?: () => Promise<unknown>;
  matches?: (name: string) => boolean;
};

const renderSection = (lineage: Lineage | null, here: string, options: Options = {}) =>
  renderWithApp(
    <InheritedSection
      here={here}
      prov={lineage && provenance(lineage)}
      loadError={options.loadError ?? null}
      onRetry={options.onRetry ?? (() => Promise.resolve())}
      catalog={{}}
      matches={options.matches}
      onOverride={options.onOverride}
    />
  );

/** The heading of each group of flags or parents, top to bottom. */
const headings = () => screen.queryAllByRole('heading', { level: 2 }).map((h) => h.textContent);

/** The group of the flags the parent at path serves. */
const groupOf = (path: string) => within(screen.getByRole('region', { name: `From ${path}` }));

/** The parents that serve nothing here, nearest first, each with why. */
const others = (name = 'Parents that serve nothing here') =>
  within(screen.getByRole('region', { name }))
    .getAllByRole('listitem')
    .map((li) => li.textContent);

/** Opens the details of the inherited flag name. */
const openDetails = async (user: ReturnType<typeof renderSection>['user'], name: string) => {
  const button = screen.getByRole('button', { name: (n) => n.replace(/\s/g, '') === `${name}details` });
  await user.click(button);
  return within(document.getElementById(button.getAttribute('aria-controls')!)!);
};

const lineage: Lineage = {
  inheritable: true,
  layers: [
    { path: '/prod/eu/', status: 'ok', rules: { beta: on } },
    { path: '/prod/', status: 'ok', rules: { beta: off, gamma: on } },
    { path: '/', status: 'ok', rules: { gamma: off, delta: { type: 'string', value: 'x' } } },
  ],
  sources: { beta: '/prod/eu/', gamma: '/prod/', delta: '/' },
};

test('each parent that serves flags here heads a group of them, nearest first', () => {
  renderSection(lineage, '/prod/eu/');
  assert.deepEqual(headings(), ['From /prod/ 1', 'From / 1']);
  const prod = groupOf('/prod/');
  assert.ok(prod.getByText('gamma'));
  assert.equal(prod.getByRole('link', { name: '/prod/' }).getAttribute('href'), '/prod');
  assert.match(prod.getByText(/^Also defines, overridden nearer:/).textContent ?? '', /beta \(by this chamber\)$/);

  const root = groupOf('/');
  assert.ok(root.getByText('delta'));
  assert.match(root.getByText(/^Also defines, overridden nearer:/).textContent ?? '', /gamma \(by \/prod\/\)$/);
});

test('a parent with nothing to serve here says why, in the order they are checked', () => {
  renderSection(
    {
      inheritable: true,
      layers: [
        { path: '/a/b/c/d/', status: 'ok', rules: { beta: on } },
        { path: '/a/b/c/', status: 'missing' },
        { path: '/a/b/', status: 'ok' },
        { path: '/a/', status: 'ok', rules: { beta: off } },
        { path: '/', status: 'ok', rules: { gamma: on } },
      ],
      sources: { beta: '/a/b/c/d/', gamma: '/' },
    },
    '/a/b/c/d/'
  );
  assert.deepEqual(others(), [
    '/a/b/c/ No chamber at this path.',
    '/a/b/ Has no flags.',
    '/a/ Overridden nearer: beta (by this chamber).',
  ]);
  assert.ok(groupOf('/').getByText('gamma'));
});

test('a parent whose flags a farther seal hides says so', () => {
  renderSection(
    {
      inheritable: true,
      layers: [
        { path: '/prod/eu/', status: 'ok', rules: { gamma: on } },
        { path: '/prod/', status: 'ok', rules: { beta: on, gamma: off } },
        { path: '/', status: 'ok', rules: { beta: { ...off, sealed: true } } },
      ],
      sources: { beta: '/', gamma: '/prod/eu/' },
      sealedBy: { beta: '/' },
      hidden: { beta: ['/prod/'] },
    },
    '/prod/eu/'
  );
  assert.deepEqual(others(), [
    '/prod/ Overridden nearer: gamma (by this chamber). Hidden by a seal: beta (sealed by /).',
  ]);
});

test('a parent that serves flags lists the ones a farther seal hides', () => {
  renderSection(
    {
      inheritable: true,
      layers: [
        { path: '/prod/eu/', status: 'ok' },
        { path: '/prod/', status: 'ok', rules: { beta: on, gamma: on } },
        { path: '/', status: 'ok', rules: { beta: { ...off, sealed: true } } },
      ],
      sources: { beta: '/', gamma: '/prod/' },
      sealedBy: { beta: '/' },
      hidden: { beta: ['/prod/'] },
    },
    '/prod/eu/'
  );
  assert.equal(
    groupOf('/prod/').getByText(/^Also defines, hidden by a seal:/).textContent,
    'Also defines, hidden by a seal: beta (sealed by /)'
  );
});

test('a parent that cannot be read says why, and the flags it defines are not attributed', () => {
  renderSection(
    {
      inheritable: true,
      layers: [
        { path: '/prod/eu/', status: 'ok', rules: { beta: on } },
        { path: '/prod/', status: 'invalid', error: 'flag "beta": unknown field "overrides"' },
        { path: '/', status: 'ok', rules: { gamma: on, delta: off } },
      ],
      sources: null,
      error: 'chamber /prod/ cannot be parsed',
    },
    '/prod/eu/'
  );
  // the inherited view cannot be built, so nothing is served or said to be hidden
  assert.deepEqual(headings(), ['Parent chambers ']);
  assert.deepEqual(others('Parent chambers'), [
    '/prod/ Can’t be read: flag "beta": unknown field "overrides"',
    '/ Defines 2 flags.',
  ]);
});

test('an ancestor the server does not consult is not inherited', () => {
  renderSection(
    {
      inheritable: true,
      layers: [
        { path: '/prod/', status: 'ok', rules: { beta: on } },
        // the server consults no chamber at the root
      ],
      sources: { beta: '/prod/' },
    },
    '/prod/'
  );
  assert.deepEqual(others(), ['/ This server doesn’t apply its flags here.']);
});

test('a server that does not apply inheritance says so, and lists no parent', () => {
  renderSection(
    {
      inheritable: false,
      layers: [{ path: '/prod/', status: 'ok', rules: { beta: on } }],
      sources: { beta: '/prod/' },
    },
    '/prod/'
  );
  assert.ok(screen.getByText(/^This server doesn’t apply inheritance, so this chamber serves only its own flags\./));
  assert.deepEqual(headings(), []);
});

test('an editor can override an inherited flag, and its details say what that does', async () => {
  const onOverride = vi.fn();
  const { user } = renderSection(lineage, '/prod/eu/', { onOverride });
  const details = await openDetails(user, 'gamma');
  const how = details.getByText(/^To change it everywhere/);
  assert.equal(
    how.textContent,
    'To change it everywhere it is served, edit it in /prod/. Overriding it copies this definition into /prod/eu/ for editing. After you save, changes to it in /prod/ no longer reach this chamber.'
  );
  assert.equal(within(how).getByRole('link', { name: '/prod/' }).getAttribute('href'), '/prod');
  await user.click(screen.getByRole('button', { name: 'Override gamma' }));
  assert.deepEqual(onOverride.mock.calls, [['gamma', on]]);
});

test('a user who cannot edit is offered no override', async () => {
  const { user } = renderSection(lineage, '/prod/eu/');
  const details = await openDetails(user, 'gamma');
  assert.equal(
    details.getByText(/^To change it everywhere/).textContent,
    'To change it everywhere it is served, edit it in /prod/.'
  );
  assert.ok(!screen.queryByRole('button', { name: /^Override/ }));
});

test('while looking for flags, only the groups with matches are shown, and how many match', () => {
  const { layers, ...rest } = lineage;
  const [own, prod, root] = layers;
  renderSection(
    {
      ...rest,
      layers: [own, { ...prod, rules: { ...prod.rules, epsilon: off } }, root],
      sources: { ...rest.sources, epsilon: '/prod/' },
    },
    '/prod/eu/',
    { matches: (name) => name === 'gamma' }
  );
  assert.deepEqual(headings(), ['From /prod/ 1 of 2']);
  assert.ok(!screen.queryByText('epsilon'));
  assert.ok(!screen.queryByText(/^Also defines/));
});

test('a sealed inherited flag cannot be overridden, and says where to change it', async () => {
  const { user } = renderSection(
    {
      inheritable: true,
      layers: [
        { path: '/prod/eu/', status: 'ok' },
        { path: '/prod/', status: 'ok', rules: { beta: { ...on, sealed: true } } },
        { path: '/', status: 'missing' },
      ],
      sources: { beta: '/prod/' },
      sealedBy: { beta: '/prod/' },
    },
    '/prod/eu/',
    { onOverride: vi.fn() }
  );
  const details = await openDetails(user, 'beta');
  assert.ok(!screen.queryByRole('button', { name: 'Override beta' }));
  assert.equal(
    details.getByText(/seals/, { selector: 'p' }).textContent,
    '/prod/ seals beta, so this chamber can’t override it. To change it, edit it in /prod/.'
  );
});

test('when the parents cannot be loaded, the section says why and retries on request', async () => {
  let finish = () => undefined as void;
  const onRetry = vi.fn(() => new Promise<void>((resolve) => (finish = resolve)));
  const { user } = renderSection(null, '/prod/eu/', { loadError: new Error('storage unavailable'), onRetry });
  assert.ok(screen.getByText('Couldn’t load the parent chambers: storage unavailable'));
  assert.deepEqual(headings(), []);

  const retry = screen.getByRole<HTMLButtonElement>('button', { name: 'Retry' });
  await user.click(retry);
  assert.equal(onRetry.mock.calls.length, 1);
  assert.equal(retry.disabled, true);
  finish();
  await waitFor(() => assert.equal(retry.disabled, false));
});
