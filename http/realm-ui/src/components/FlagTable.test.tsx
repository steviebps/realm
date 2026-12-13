import { test } from 'vitest';
import assert from 'node:assert/strict';
import { screen, within } from '@testing-library/react';
import type { Catalog, Flag, Lineage, Rules } from '../models/response.ts';
import { renderWithApp } from '../test/render.tsx';
import { get, provenance } from '../utils/provenance.ts';
import { ChamberRef, FlagRow, FlagTable, PathLink } from './FlagTable.tsx';

// The flag table: each flag's value, targeting, where it comes from, and its details, as a chamber's own rows show
// them (built from a lineage, as ChamberView builds them).

const off: Flag = { type: 'boolean', value: false };
const on: Flag = { type: 'boolean', value: true };
const FUTURE = '2099-01-01T00:00:00Z';
const PAST = '2020-01-01T00:00:00Z';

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

/** The row of the flag name, and its cells: the flag, its default, its targeting, and its actions. */
const rowOf = (name: string) => {
  const row = detailsButton(name).closest<HTMLElement>('[role="row"]')!;
  const [flag, value, targeting, actions] = within(row).getAllByRole('cell');
  return { row: within(row), flag, value, targeting, actions };
};

/** Opens the details of the flag name, returning them. */
const open = async (user: ReturnType<typeof renderOwn>['user'], name: string) => {
  const button = detailsButton(name);
  await user.click(button);
  return within(document.getElementById(button.getAttribute('aria-controls')!)!);
};

test('the table has a column per part of a flag', () => {
  renderOwn(lineageOf(['/', { beta: off }]));
  const table = screen.getByRole('table', { name: 'Flags' });
  assert.deepEqual(
    within(table)
      .getAllByRole('columnheader')
      .map((h) => h.textContent),
    ['Flag', 'Default', 'Targeting', 'Actions']
  );
});

test('each flag shows its type and its default as it serves it', () => {
  renderOwn(
    lineageOf([
      '/',
      {
        a: on,
        b: off,
        c: { type: 'string', value: 'blue' },
        d: { type: 'number', value: 42 },
        e: { type: 'custom', value: { tiers: [1, 2] } },
      },
    ])
  );
  const shown = ['a', 'b', 'c', 'd', 'e'].map((name) => {
    const { flag, value } = rowOf(name);
    return [flag.textContent?.slice(`${name} details`.length), value.textContent];
  });
  assert.deepEqual(shown, [
    ['boolean', 'true'],
    ['boolean', 'false'],
    ['string', '"blue"'],
    ['number', '42'],
    ['custom', '{"tiers":[1,2]}'],
  ]);
  assert.equal(within(rowOf('c').value).getByText('"blue"').getAttribute('title'), '"blue"');
});

test('the targeting column sums up rules, rollouts, and schedules still to come', () => {
  const rule = { value: true, clauses: [{ attribute: 'tenantId', op: 'in' as const, values: ['t1'] }] };
  const rollout = { ...rule, rollout: { percentage: 10 } };
  renderOwn(
    lineageOf([
      '/',
      {
        none: off,
        rules: { ...off, targeting: [rule, rollout] },
        rollouts: { ...off, targeting: [rollout] },
        scheduled: { ...off, targeting: [{ ...rule, schedule: { start: FUTURE } }, rule] },
        allScheduled: { ...off, targeting: [{ ...rule, schedule: { end: FUTURE } }] },
        ended: { ...off, targeting: [{ ...rule, schedule: { end: PAST } }] },
      },
    ])
  );
  const summary = (name: string) => rowOf(name).targeting.textContent;
  assert.equal(summary('none'), 'None');
  assert.equal(summary('rules'), '2 rules1 with gradual rollout');
  assert.equal(summary('rollouts'), '1 rulegradual rollout');
  assert.equal(summary('scheduled'), '2 rules1 scheduled');
  assert.equal(summary('allScheduled'), '1 rulescheduled');
  assert.equal(summary('ended'), '1 rule');
});

test('a flag whose targeting is off says it serves its default and keeps its rules', async () => {
  const rule = { value: true };
  const { user } = renderOwn(lineageOf(['/', { beta: { ...off, pausedTargeting: [rule, rule] } }]));
  const { row, targeting } = rowOf('beta');
  assert.equal(targeting.textContent, 'Off: serves the default2 rules kept');
  assert.equal(
    row.getByText('Targeting off').closest('[title]')?.getAttribute('title'),
    'Its rules are kept but not applied: every context gets the default.'
  );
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
  assert.equal(document.getElementById(button.getAttribute('aria-controls')!)?.hidden, true);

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
  assert.equal(
    row.getByText('temporary').closest('[title]')?.getAttribute('title'),
    'Temporary: meant to be removed once it has served its purpose'
  );

  const details = await open(user, 'pageSize');
  const term = (name: string) => details.getByText(name, { selector: 'dt' }).nextElementSibling?.textContent;
  assert.equal(term('Description'), 'Items per page');
  assert.equal(term('Owner'), 'search team');
  assert.equal(term('Lifecycle'), 'Temporary: meant to be removed once it has served its purpose');
  assert.equal(term('Allowed values'), 'from 1 to 50');
});

test('an override shows what it serves instead of the parent’s definition, and the chain of definitions', async () => {
  const { user } = renderOwn(lineageOf(['/prod/', { beta: on }], ['/', { beta: off }]));
  const { row, value } = rowOf('beta');
  const badge = row.getByText('Overrides').closest('[title]')!;
  assert.equal(badge.textContent, 'Overrides /');
  assert.equal(badge.getAttribute('title'), "Replaces /'s definition entirely: its default and all of its rules.");
  assert.equal(value.textContent, 'trueinstead of false');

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
  const { value } = rowOf('beta');
  assert.equal(value.textContent, 'falsesame as /’s definition');
  assert.equal(
    within(value)
      .getByText(/same as/)
      .getAttribute('title'),
    'Changes to it in / no longer reach this chamber.'
  );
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
  assert.equal(rowOf('color').value.textContent, '"false"instead of false (boolean)');
  assert.equal(rowOf('beta').value.textContent, 'falseinstead of false · 1 rule (rules differ)');
  assert.equal(rowOf('gamma').value.textContent, 'falseinstead of false · 2 paused rules');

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
  const { row } = rowOf('beta');
  assert.equal(
    row.getByText('Sealed').closest('[title]')?.getAttribute('title'),
    "Chambers below /prod/ can't override it."
  );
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
  const { row, value } = rowOf('beta');
  const badge = row.getByText('Hidden: sealed by').closest('[title]')!;
  assert.equal(badge.textContent, 'Hidden: sealed by /');
  assert.equal(badge.getAttribute('title'), '/ seals this flag, so its definition is served here instead of this one.');
  // the hidden definition's own seal is not in force
  assert.ok(!row.queryByText('Sealed'));
  // it is not served, so it overrides nothing
  assert.equal(value.textContent, 'true');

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
      ['/prod/', { beta: { type: 'string', value: 'x' } }],
      ['/', { beta: { ...off, sealed: true } }]
    ),
    sources: { beta: '/' },
    sealedBy: { beta: '/' },
    hidden: { beta: ['/prod/eu/', '/prod/'] },
  };
  const served = provenance(lineage).inherited!.beta;
  const { user } = renderWithApp(
    <FlagTable label="Inherited">
      <FlagRow name="beta" flag={served.flag} served={served} here="/prod/eu/" catalog={{}} muted />
    </FlagTable>
  );
  const details = await open(user, 'beta');
  assert.ok(details.getByText(/^Its seal hides the definitions these chambers saved before it/));
  const hidden = details.getByText(/^Its seal hides/).nextElementSibling!;
  assert.deepEqual(
    within(hidden as HTMLElement)
      .getAllByRole('listitem')
      .map((li) => li.textContent),
    ['This chamberNo targeting: every context gets true.', '/prod/No targeting: every context gets "x". (string)']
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
