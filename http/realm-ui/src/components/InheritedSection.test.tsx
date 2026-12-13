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
};

/** Renders the inherited section of the chamber lineage is the lineage of. */
const renderSection = (lineage: Lineage | null, here: string, options: Options = {}) =>
  renderWithApp(
    <InheritedSection
      here={here}
      prov={lineage && provenance(lineage)}
      loadError={options.loadError ?? null}
      onRetry={options.onRetry ?? (() => Promise.resolve())}
      catalog={{}}
      onOverride={options.onOverride}
    />
  );

/** The parent chambers listed, nearest first, each as the text of its card or line. */
const parents = () =>
  within(screen.getByRole('list', { name: 'Parent chambers, nearest first' }))
    .getAllByRole('listitem')
    .filter((li) => li.parentElement?.getAttribute('aria-label') === 'Parent chambers, nearest first');

/** The card of the parent at path. */
const cardOf = (path: string) =>
  within(screen.getByRole('table', { name: `Flags inherited from ${path}` }).closest('li')!);

/** Opens the details of the inherited flag name. */
const openDetails = async (user: ReturnType<typeof renderSection>['user'], name: string) => {
  const button = screen.getByRole('button', { name: (n) => n.replace(/\s/g, '') === `${name}details` });
  await user.click(button);
  return within(document.getElementById(button.getAttribute('aria-controls')!)!);
};

/** /prod/eu/ overrides beta; /prod/ serves gamma and is overridden on beta; / serves delta and is overridden on gamma. */
const lineage: Lineage = {
  inheritable: true,
  layers: [
    { path: '/prod/eu/', status: 'ok', rules: { beta: on } },
    { path: '/prod/', status: 'ok', rules: { beta: off, gamma: on } },
    { path: '/', status: 'ok', rules: { gamma: off, delta: { type: 'string', value: 'x' } } },
  ],
  sources: { beta: '/prod/eu/', gamma: '/prod/', delta: '/' },
};

test('each parent that serves flags here gets a card of them, nearest first, read only', () => {
  renderSection(lineage, '/prod/eu/');
  const heading = screen.getByRole('heading', { level: 2 });
  assert.equal(heading.textContent, 'Inherited 2Read only');
  assert.match(screen.getByText(/^Served here because/).textContent ?? '', /the first that defines a flag wins/);

  assert.deepEqual(
    parents().map((li) => within(li).getByRole('heading', { level: 3 }).textContent),
    ['From /prod/ · , parent', 'From / · , 2 levels up']
  );
  const prod = cardOf('/prod/');
  assert.ok(prod.getByText('1 served here'));
  assert.ok(prod.getByText('gamma'));
  assert.equal(prod.getByRole('link', { name: '/prod/' }).getAttribute('href'), '/prod');
  assert.match(prod.getByText(/^Also defines, overridden nearer:/).textContent ?? '', /beta \(by this chamber\)$/);

  const root = cardOf('/');
  assert.ok(root.getByText('delta'));
  assert.match(root.getByText(/^Also defines, overridden nearer:/).textContent ?? '', /gamma \(by \/prod\/\)$/);
});

test('a parent with nothing to serve here says why, on one line', () => {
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
  assert.deepEqual(
    parents()
      .slice(0, 3)
      .map((li) => li.textContent),
    [
      '/a/b/c/ · , parent — , No chamber at this path, so nothing is inherited from it.',
      '/a/b/ · , 2 levels up — , Has no flags, so nothing is inherited from it.',
      '/a/ · , 3 levels up — , Nothing is inherited from it. Every flag it defines is overridden nearer: beta (by this chamber).',
    ]
  );
  assert.ok(cardOf('/').getByText('gamma'));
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
  const [prod] = parents();
  assert.equal(
    prod.textContent,
    '/prod/ · , parent — , Nothing is inherited from it. Overridden nearer: gamma (by this chamber). Hidden by a seal: beta (sealed by /).'
  );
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
    cardOf('/prod/').getByText(/^Also defines, hidden by a seal:/).textContent,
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
  // the inherited view cannot be built, so nothing is counted or served
  assert.equal(screen.getByRole('heading', { level: 2 }).textContent, 'Inherited ');
  assert.deepEqual(
    parents().map((li) => li.textContent),
    [
      '/prod/ · , parent — , Can\'t be read: flag "beta": unknown field "overrides"',
      '/ · , 2 levels up — , Defines 2 flags.',
    ]
  );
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
  assert.deepEqual(
    parents().map((li) => li.textContent),
    ['/ · , not inherited — , Flags defined in / are not served here.']
  );
  assert.equal(screen.getByText('Nothing is inherited here.').tagName, 'P');
  assert.ok(!screen.queryByText('Read only'));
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
  assert.ok(!screen.queryByRole('list', { name: 'Parent chambers, nearest first' }));
});

test('an editor can override an inherited flag from its details', async () => {
  const onOverride = vi.fn();
  const { user } = renderSection(lineage, '/prod/eu/', { onOverride });
  const details = await openDetails(user, 'gamma');
  assert.equal(details.getByRole('link', { name: 'Open /prod/' }).getAttribute('href'), '/prod');
  assert.equal(
    details.getByText(/^Copies this definition into/).textContent,
    'Copies this definition into /prod/eu/ for editing. After you save, changes to gamma in /prod/ no longer reach this chamber.'
  );
  await user.click(details.getByRole('button', { name: 'Override in this chamber…' }));
  assert.deepEqual(onOverride.mock.calls, [['gamma', on]]);
});

test('a user who cannot edit is offered no override', async () => {
  const { user } = renderSection(lineage, '/prod/eu/');
  const details = await openDetails(user, 'gamma');
  assert.ok(details.getByRole('link', { name: 'Open /prod/' }));
  assert.ok(!details.queryByRole('button', { name: 'Override in this chamber…' }));
  assert.ok(!details.queryByText(/^Copies this definition into/));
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
  assert.ok(!details.queryByRole('button', { name: 'Override in this chamber…' }));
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
  assert.ok(!screen.queryByRole('list', { name: 'Parent chambers, nearest first' }));

  const retry = screen.getByRole<HTMLButtonElement>('button', { name: 'Retry' });
  await user.click(retry);
  assert.equal(onRetry.mock.calls.length, 1);
  assert.equal(retry.disabled, true);
  finish();
  await waitFor(() => assert.equal(retry.disabled, false));
});
