import { test } from 'vitest';
import assert from 'node:assert/strict';
import { screen, waitFor, within } from '@testing-library/react';
import { FakeRealm, failure } from '../test/server.ts';
import { renderWithApp } from '../test/render.tsx';
import { ChamberTree } from './ChamberTree.tsx';

// The chamber tree: links to each parent of the chamber shown, the chambers beside them, and the ones beneath it.

const none = { rules: {} };

const tree = () => within(screen.getByRole('navigation', { name: 'Chambers' }));

/** Each link of the tree, top to bottom, as its text and where it leads. */
const links = () =>
  tree()
    .getAllByRole('link')
    .map((link) => [link.textContent, link.getAttribute('href')]);

test('the tree shows each parent, the chambers beside them, and the ones beneath', async () => {
  new FakeRealm()
    .seed({ '/': none, '/dev/': none, '/dev/hidden/': none, '/prod/': none, '/prod/eu/': none, '/prod/us/': none })
    .seed({ '/prod/eu/loc-1/': none })
    .install();
  renderWithApp(<ChamberTree path="/prod/eu/" />);
  await waitFor(() =>
    assert.deepEqual(links(), [
      ['/', '/'],
      ['dev', '/dev'],
      ['prod', '/prod'],
      ['eu', '/prod/eu'],
      ['loc-1', '/prod/eu/loc-1'],
      ['us', '/prod/us'],
    ])
  );
  const current = tree()
    .getAllByRole('link')
    .filter((link) => link.getAttribute('aria-current') === 'page');
  assert.deepEqual(
    current.map((link) => link.textContent),
    ['eu']
  );
});

test('the tree encodes names, so each stays one chamber', async () => {
  new FakeRealm().seed({ '/': none, '/https:x/': none, '/a b?c#d/': none, '/100%/': none }).install();
  renderWithApp(<ChamberTree path="/" />);
  await waitFor(() =>
    assert.deepEqual(links().slice(1).sort(), [
      ['100%', '/100%25'],
      ['a b?c#d', '/a%20b%3Fc%23d'],
      ['https:x', '/https%3Ax'],
    ])
  );
});

test('a parent the user may not read is shown without the chambers beside it', async () => {
  new FakeRealm()
    .seed({ '/': none, '/dev/': none, '/prod/': none, '/prod/eu/': none })
    .on((call) => (call.path === '/v1/chambers/' ? failure(403, 'forbidden') : undefined))
    .install();
  renderWithApp(<ChamberTree path="/prod/" />);
  await tree().findByRole('link', { name: 'eu' });
  assert.deepEqual(
    links().map(([name]) => name),
    ['/', 'prod', 'eu']
  );
  assert.ok(!screen.queryByText(/Could not list/));
});

test('a chamber the server does not list yet is still shown where it would be', async () => {
  new FakeRealm().seed({ '/': none, '/dev/': none, '/staging/': none }).install();
  renderWithApp(<ChamberTree path="/prod/" />);
  await waitFor(() =>
    assert.deepEqual(
      links().map(([name]) => name),
      ['/', 'dev', 'prod', 'staging']
    )
  );
});

test('a level of many chambers lists the first ones, and the one open, until asked for the rest', async () => {
  const names = Array.from({ length: 40 }, (_, i) => `t-${String(i).padStart(2, '0')}`);
  new FakeRealm().seed({ '/': none, ...Object.fromEntries(names.map((n) => [`/${n}/`, none])) }).install();
  const { user } = renderWithApp(<ChamberTree path="/t-35/" />);
  await user.click(await screen.findByRole('button', { name: 'Show 9 more' }));
  assert.deepEqual(
    links().map(([name]) => name),
    ['/', ...names]
  );
  assert.ok(!screen.queryByRole('button', { name: /more$/ }));
});

test('off a chamber’s page, no chamber is the current page', async () => {
  new FakeRealm().seed({ '/': none, '/prod/': none }).install();
  renderWithApp(<ChamberTree path="/" current={false} />);
  await tree().findByRole('link', { name: 'prod' });
  assert.equal(tree().getByRole('link', { name: '/' }).getAttribute('aria-current'), null);
});
