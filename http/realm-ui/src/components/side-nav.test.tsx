import { test } from 'vitest';
import assert from 'node:assert/strict';
import { screen, within } from '@testing-library/react';
import { Route, Routes } from 'react-router-dom';
import { renderWithApp } from '../test/render.tsx';
import { SideNav } from './side-nav.tsx';

// The side navigation: a link to each child chamber, below the one shown.

/** Renders the navigation at url under a catch-all route, as the app does. */
const renderAt = (url: string, directories: string[]) =>
  renderWithApp(
    <Routes>
      <Route path="*" element={<SideNav directories={directories} />} />
    </Routes>,
    { url }
  );

const hrefs = () =>
  within(screen.getByRole('navigation', { name: 'Child chambers' }))
    .getAllByRole('link')
    .map((link) => [link.textContent, link.getAttribute('href')]);

test('the side navigation links each child chamber below the one shown', () => {
  renderAt('/prod/', ['eu/', 'us/']);
  assert.deepEqual(hrefs(), [
    ['eu', '/prod/eu/'],
    ['us', '/prod/us/'],
  ]);
});

test('the side navigation links a child chamber from a path without a trailing slash', () => {
  renderAt('/prod', ['eu/']);
  assert.deepEqual(hrefs(), [['eu', '/prod/eu/']]);
});

test('the side navigation encodes child names, so each stays one chamber below this one', () => {
  renderAt('/', ['https:x/', 'a b?c#d/', '100%/']);
  assert.deepEqual(hrefs(), [
    ['https:x', '/https%3Ax/'],
    ['a b?c#d', '/a%20b%3Fc%23d/'],
    ['100%', '/100%25/'],
  ]);
});
