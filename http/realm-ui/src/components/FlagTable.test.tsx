import { test } from 'vitest';
import assert from 'node:assert/strict';
import { screen, within } from '@testing-library/react';
import type { Catalog, Flag, Lineage, Rules } from '../models/response.ts';
import { defined } from '../test/defined.ts';
import { controlledBy, renderWithApp } from '../test/render.tsx';
import { get, provenance } from '../utils/provenance.ts';
import { ChamberRef, PathLink } from './ChamberName.tsx';
import { FlagRow, FlagTable } from './FlagTable.tsx';

// The flag table: what each flag is, what it serves, where it comes from, and its details, as a chamber's own rows
// show them (built from a lineage, as ChamberView builds them).

const off: Flag = { type: 'boolean', value: false };
const on: Flag = { type: 'boolean', value: true };

/** A lineage of here (nearest first) where each chamber defines the given flags. */
const lineageOf = (...layers: [string, Rules | undefined][]): Lineage => {
  const sources: Record<string, string> = {};
  for (const [path, rules] of layers) for (const key of Object.keys(rules ?? {})) sources[key] ??= path;
  return {
    inheritable: true,
    layers: layers.map(([path, rules]) => (rules ? { path, status: 'ok', rules } : { path, status: 'missing' })),
    sources,
  };
};

/** Renders the chamber's own flags of lineage as ChamberView does, each with its provenance and seal. */
const renderOwn = (lineage: Lineage, catalog: Catalog = {}) => {
  const prov = provenance(lineage);
  const [{ path: here, rules = {} }] = lineage.layers;
  return renderWithApp(
    <FlagTable label="Flags">
      {Object.keys(rules)
        .sort()
        .map((name) => (
          <FlagRow
            key={name}
            name={name}
            flag={rules[name]}
            served={get(prov.own, name)}
            here={here}
            catalog={catalog}
            hiddenBy={get(prov.sealedBy, name)}
          />
        ))}
    </FlagTable>
  );
};

/**
 * The button that opens the details of the flag name, named "<name> details". jsdom joins the name's parts without
 * the space a browser keeps, so spaces are ignored.
 */
const detailsButton = (name: string) =>
  screen.getByRole('button', { name: (accessible) => accessible.replace(/\s/g, '') === `${name}details` });

/** The row of the flag name, and its cells: the flag, what it serves, and its actions. */
const rowOf = (name: string) => {
  const row = defined(detailsButton(name).closest<HTMLElement>('[role="row"]'));
  const [flag, serves, actions] = within(row).getAllByRole('cell');
  return { row: within(row), flag, serves, actions };
};

/** Opens the details of the flag name, returning them. */
const open = async (user: ReturnType<typeof renderOwn>['user'], name: string) => {
  const button = detailsButton(name);
  await user.click(button);
  return within(controlledBy(button));
};

test('the table has a column per part of a flag', () => {
  renderOwn(lineageOf(['/', { beta: off }]));
  const table = screen.getByRole('table', { name: 'Flags' });
  assert.deepEqual(
    within(table)
      .getAllByRole('columnheader')
      .map((h) => h.textContent),
    ['Flag', 'Serves', 'Actions']
  );
});

test('each flag says what it serves, in the order it is decided', () => {
  renderOwn(
    lineageOf([
      '/',
      {
        a: { ...off, targeting: [{ value: true, rollout: { percentage: 10 } }] },
        b: { type: 'string', value: 'blue' },
      },
    ])
  );
  const says = (name: string) =>
    within(rowOf(name).serves)
      .getAllByRole('listitem')
      .map((li) => li.textContent);
  assert.deepEqual(says('a'), ['true for 10% of keys', 'false for everyone else']);
  assert.deepEqual(says('b'), ['blue for everyone']);
});

test('a flag whose targeting is off says it serves its default and keeps its rules', async () => {
  const rule = { value: true };
  const { user } = renderOwn(lineageOf(['/', { beta: { ...off, pausedTargeting: [rule, rule] } }]));
  assert.ok(within(rowOf('beta').serves).getByText(/for everyone, while targeting is off/));
  const details = await open(user, 'beta');
  assert.ok(details.getByText('Targeting off: every context gets false.'));
  assert.ok(details.getByText('Paused rule 1: If everyone → serve true'));
  assert.ok(
    details.getByText((_, el) =>
      /^Chambers below this chamber that override beta still serve their own definitions\./.test(
        el?.tagName === 'P' ? (el.textContent ?? '') : ''
      )
    )
  );
});

test('a flag’s details say what it serves, with catalog labels', async () => {
  const flag: Flag = {
    ...off,
    targeting: [
      {
        id: 'acme',
        clauses: [{ attribute: 'tenantId', op: 'in', values: ['t1', 't2'] }],
        value: true,
        rollout: { percentage: 25, bucketBy: 'userId' },
      },
    ],
  };
  const { user } = renderOwn(lineageOf(['/', { beta: flag }]), { tenantId: { t1: 'Acme' } });
  const button = detailsButton('beta');
  assert.equal(button.getAttribute('aria-expanded'), 'false');
  assert.equal(controlledBy(button).hidden, true);

  const details = await open(user, 'beta');
  assert.equal(button.getAttribute('aria-expanded'), 'true');
  assert.ok(details.getByText('Default: false'));
  assert.ok(details.getByText('Rule 1 (acme): If tenantId is one of Acme, t2 → serve true to 25% (by userId)'));

  await user.click(button);
  assert.equal(button.getAttribute('aria-expanded'), 'false');
});

test('a flag says what it is, who owns it, how long it should live, and what values it allows', async () => {
  const flag: Flag = {
    type: 'number',
    value: 5,
    description: 'Items per page',
    owner: 'search team',
    lifecycle: 'temporary',
    constraints: { minimum: 1, maximum: 50 },
  };
  const { user } = renderOwn(lineageOf(['/', { pageSize: flag }]));
  const { row } = rowOf('pageSize');
  assert.ok(row.getByText('Items per page'));
  assert.ok(row.getByText(/^Owned by search team/));
  assert.equal(
    row.getByText('temporary').getAttribute('title'),
    'Temporary: meant to be removed once it has served its purpose'
  );

  const details = await open(user, 'pageSize');
  const term = (name: string) => details.getByText(name, { selector: 'dt' }).nextElementSibling?.textContent;
  assert.equal(term('Type'), 'number');
  assert.equal(term('Description'), 'Items per page');
  assert.equal(term('Owner'), 'search team');
  assert.equal(term('Lifecycle'), 'Temporary: meant to be removed once it has served its purpose');
  assert.equal(term('Allowed values'), 'from 1 to 50');
});

test('an override shows what it serves instead of the parent’s definition, and the chain of definitions', async () => {
  const { user } = renderOwn(lineageOf(['/prod/', { beta: on }], ['/', { beta: off }]));
  const note = rowOf('beta').row.getByText(/^Overrides/);
  assert.equal(note.textContent, 'Overrides /, which serves false');
  assert.equal(note.getAttribute('title'), "Replaces /'s definition entirely: its default and all of its rules.");

  const details = await open(user, 'beta');
  assert.ok(details.getByText('Defined in these chambers, nearest first:'));
  assert.ok(details.getByText('This chamber'));
  assert.ok(details.getByText('This definition is served here'));
  assert.equal(details.getByRole('link', { name: '/' }).getAttribute('href'), '/');
  assert.ok(details.getByText('Overridden by this chamber'));
  assert.ok(details.getByText('No targeting: every context gets false.'));
  assert.match(
    details.getByText(/If you delete it here/).textContent ?? '',
    /^If you delete it here, this chamber serves \/’s definition again\.$/
  );
});

test('an override the same as the parent’s definition says so', () => {
  renderOwn(lineageOf(['/prod/', { beta: off }], ['/', { beta: off }]));
  const note = rowOf('beta').row.getByText(/^Overrides/);
  assert.equal(note.textContent, 'Overrides / with the same definition');
  assert.equal(note.getAttribute('title'), 'Changes to it in / no longer reach this chamber.');
});

test('an override says when the parent’s definition has another type or other rules', async () => {
  const rule = (tenant: string) => ({
    value: true,
    clauses: [{ attribute: 'tenantId', op: 'in' as const, values: [tenant] }],
  });
  const { user } = renderOwn(
    lineageOf(
      [
        '/prod/',
        {
          color: { type: 'string', value: 'false' },
          beta: { ...off, targeting: [rule('t2')] },
          gamma: off,
        },
      ],
      [
        '/',
        {
          color: off,
          beta: { ...off, targeting: [rule('t1')] },
          gamma: { ...off, pausedTargeting: [rule('t1'), rule('t2')] },
        },
      ]
    )
  );
  const note = (name: string) => rowOf(name).row.getByText(/^Overrides/).textContent;
  assert.equal(note('color'), 'Overrides /, which serves false (boolean)');
  assert.equal(note('beta'), 'Overrides /, which serves false with 1 rule (rules differ)');
  assert.equal(note('gamma'), 'Overrides /, which serves false with 2 paused rules');

  const details = await open(user, 'color');
  assert.ok(details.getByText('Type differs: boolean.'));
});

test('an override that describes nothing shows what the definition it overrides says, and where from', async () => {
  const { user } = renderOwn(
    lineageOf(['/prod/', { beta: on }], ['/', { beta: { ...off, description: 'New checkout', owner: 'payments' } }])
  );
  assert.ok(rowOf('beta').row.getByText('New checkout'));
  const details = await open(user, 'beta');
  const term = (name: string) => details.getByText(name, { selector: 'dt' }).nextElementSibling?.textContent;
  assert.equal(term('Description'), 'New checkout (from /)');
  assert.equal(term('Owner'), 'payments (from /)');
});

test('a sealed flag says chambers below can’t override it', async () => {
  const { user } = renderOwn(lineageOf(['/prod/', { beta: { ...on, sealed: true } }], ['/', undefined]));
  assert.ok(rowOf('beta').row.getByText('Sealed, so chambers below can’t override it'));
  const details = await open(user, 'beta');
  assert.match(
    details.getByText(/^Sealed:/).textContent ?? '',
    /^Sealed: chambers below this chamber can’t override it\.$/
  );
});

test('a definition a parent’s seal hides says it is not served, and how it can change', async () => {
  const lineage: Lineage = {
    ...lineageOf(['/prod/', { beta: { ...on, sealed: true } }], ['/', { beta: { ...off, sealed: true } }]),
    sources: { beta: '/' },
    sealedBy: { beta: '/' },
    hidden: { beta: ['/prod/'] },
  };
  const { user } = renderOwn(lineage);
  const { row } = rowOf('beta');
  assert.equal(row.getByText(/^Not served/).textContent, 'Not served, because / seals it');
  // the hidden definition's own seal is not in force
  assert.ok(!row.queryByText(/^Sealed/));
  // it is not served, so it overrides nothing
  assert.ok(!row.queryByText(/^Overrides/));

  const details = await open(user, 'beta');
  assert.equal(
    details.getByText(/^Not served:/).textContent,
    'Not served: / seals beta, so its definition is served here instead. This definition was saved before the seal. It can be deleted, but not changed.'
  );
  assert.ok(!details.queryByText(/^Sealed:/));
});

test('a sealed flag served below lists the definitions its seal hides', async () => {
  const lineage: Lineage = {
    ...lineageOf(
      ['/prod/eu/', { beta: on }],
      ['/prod/', { beta: { type: 'string', value: 'x', targeting: [{ value: 'y' }] } }],
      ['/', { beta: { ...off, sealed: true } }]
    ),
    sources: { beta: '/' },
    sealedBy: { beta: '/' },
    hidden: { beta: ['/prod/eu/', '/prod/'] },
  };
  const served = defined(provenance(lineage).inherited).beta;
  const { user } = renderWithApp(
    <FlagTable label="Inherited">
      <FlagRow name="beta" flag={served.flag} served={served} here="/prod/eu/" catalog={{}} />
    </FlagTable>
  );
  assert.equal(rowOf('beta').row.getByText(/^Sealed/).textContent, 'Sealed by /, so it can’t be overridden here');
  const details = await open(user, 'beta');
  assert.ok(details.getByText(/^Its seal hides the definitions these chambers saved before it/));
  const hidden = defined(details.getByText(/^Its seal hides/).nextElementSibling);
  assert.deepEqual(
    within(hidden as HTMLElement)
      .getAllByRole('listitem')
      // each line of a definition is an element of its own
      .map((li) => Array.from(defined(li.lastElementChild).children, (line) => line.textContent)),
    [
      ['No targeting: every context gets true.'],
      ['Default: "x"', 'Rule 1: If everyone → serve "y"', 'Type differs: string.'],
    ]
  );
  assert.equal(
    within(hidden as HTMLElement)
      .getByRole('link', { name: '/prod/' })
      .getAttribute('href'),
    '/prod'
  );
});

test('a row shows its actions, and its details show their own once opened', async () => {
  const { user } = renderWithApp(
    <FlagTable label="Flags">
      <FlagRow
        name="beta"
        flag={off}
        here="/"
        catalog={{}}
        actions={<button>Edit beta</button>}
        detailActions={<button>Override beta</button>}
      />
    </FlagTable>
  );
  assert.ok(within(rowOf('beta').actions).getByRole('button', { name: 'Edit beta' }));
  assert.ok(!screen.queryByRole('button', { name: 'Override beta' }));
  const details = await open(user, 'beta');
  assert.ok(details.getByRole('button', { name: 'Override beta' }));
});

test('a path link opens the chamber, its path encoded', () => {
  renderWithApp(
    <>
      <PathLink path="/" />
      <PathLink path="/prod/a b?/">Open </PathLink>
    </>
  );
  assert.equal(screen.getByRole('link', { name: '/' }).getAttribute('href'), '/');
  assert.equal(screen.getByRole('link', { name: 'Open /prod/a b?/' }).getAttribute('href'), '/prod/a%20b%3F');
});

test('a chamber named in a sentence is “this chamber” when it is the one shown', () => {
  renderWithApp(
    <>
      <p data-testid="here">
        <ChamberRef path="/prod/" here="/prod/" />
      </p>
      <p data-testid="other">
        <ChamberRef path="/" here="/prod/" />
      </p>
    </>
  );
  assert.equal(screen.getByTestId('here').textContent, 'this chamber');
  assert.equal(screen.getByTestId('other').textContent, '/');
});
