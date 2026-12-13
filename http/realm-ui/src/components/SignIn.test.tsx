import { test } from 'vitest';
import assert from 'node:assert/strict';
import { screen } from '@testing-library/react';
import { renderWithApp } from '../test/render.tsx';
import { SignIn } from './SignIn.tsx';

// The sign-in screen: a link per provider, returning to the page opened.

test('sign-in links each provider, returning to the page the browser opened', () => {
  window.history.replaceState(null, '', '/ui/prod/eu/?tab=keys');
  renderWithApp(
    <SignIn
      providers={[
        { name: 'okta', displayName: 'Okta', type: 'oidc' },
        { name: 'gh/enterprise', displayName: 'GitHub', type: 'github' },
      ]}
    />
  );
  assert.ok(screen.getByRole('heading', { name: 'Sign in to realm' }));
  assert.ok(screen.getByText('Use your work account to view and change flags.'));
  assert.equal(
    screen.getByRole('link', { name: 'Continue with Okta' }).getAttribute('href'),
    '/v1/auth/login/okta?returnTo=%2Fui%2Fprod%2Feu%2F%3Ftab%3Dkeys'
  );
  // a provider's name is one path segment however it is spelled
  assert.equal(
    screen.getByRole('link', { name: 'Continue with GitHub' }).getAttribute('href'),
    '/v1/auth/login/gh%2Fenterprise?returnTo=%2Fui%2Fprod%2Feu%2F%3Ftab%3Dkeys'
  );
});

test('sign-in says when the server has no provider to sign in with', () => {
  renderWithApp(<SignIn providers={[]} />);
  assert.ok(screen.getByText('Sign-in is not configured on this server. Use the API with an API key instead.'));
  assert.ok(!screen.queryByRole('link'));
});
