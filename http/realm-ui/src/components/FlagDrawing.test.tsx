import { test } from 'vitest';
import assert from 'node:assert/strict';
import { screen, within } from '@testing-library/react';
import { renderWithApp } from '../test/render.tsx';
import { FlagDrawing } from './FlagDrawing.tsx';

// A flag drawn as a flag. What its stripes are is tested in utils/stripes.test.ts.

test('a flag is a list of what it serves, in the order it is decided', () => {
  renderWithApp(
    <FlagDrawing
      name="beta"
      flag={{
        type: 'boolean',
        value: false,
        targeting: [{ value: true, rollout: { percentage: 25 } }],
      }}
      catalog={{}}
    />
  );
  const items = within(screen.getByRole('list', { name: 'What beta serves, in the order it is decided' })).getAllByRole(
    'listitem'
  );
  assert.deepEqual(
    items.map((li) => li.textContent),
    ['true for 25% of keys', 'false for everyone else']
  );
  assert.equal(items[0].querySelector<HTMLElement>('[style]')?.style.width, '25%');
});
