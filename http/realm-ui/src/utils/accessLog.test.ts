import { test } from 'vitest';
import assert from 'node:assert/strict';
import type { AccessLogEntry } from '../models/response.ts';
import { describeEntry, describeGrant, describeProvider } from './accessLog.ts';

// The access log in words. The Access page's tests cover the entries a healthy log holds; these, the rest.

const entry = (fields: Partial<AccessLogEntry> & Pick<AccessLogEntry, 'kind'>): AccessLogEntry => ({
  seq: 7,
  time: '2026-01-01T00:00:00Z',
  actor: 'realm',
  ...fields,
});

const key = { id: 'k1', name: 'web', access: 'read', path: '/', createdAt: '', createdBy: '' } as const;
const grant = { id: 'g1', role: 'editor', createdAt: '', createdBy: '' } as const;

test('describeEntry says what each kind of entry did', () => {
  const cases: [AccessLogEntry, string][] = [
    [entry({ kind: 'checkpoint', reason: 'periodic', state: { keys: { k1: key } } }), 'Checkpoint of 1 API key'],
    [
      entry({ kind: 'checkpoint', reason: 'imported', state: { keys: {} } }),
      'Imported 0 API keys kept before the access log',
    ],
    [
      entry({ kind: 'checkpoint', reason: 'adopted', state: { keys: { k1: key, k2: { ...key, id: 'k2' } } } }),
      'Adopted 2 API keys written before the signing key was set',
    ],
    [
      entry({ kind: 'checkpoint', reason: 'rotated', state: { keys: {} } }),
      'Signed a checkpoint with a new signing key',
    ],
    [entry({ kind: 'checkpoint', reason: 'repaired', discarded: [3] }), 'Repaired the log, discarding entry 3'],
    [entry({ kind: 'checkpoint', reason: 'repaired', discarded: [3, 4] }), 'Repaired the log, discarding entries 3, 4'],
    [entry({ kind: 'missing' }), 'Missing from storage'],
    [entry({ kind: 'unreadable' }), 'Cannot be read'],
    [
      entry({ kind: 'grantAdded', grant: { ...grant, emails: ['dev@other.io'], paths: ['/prod/'] } }),
      'Granted editor to dev@other.io, on /prod/',
    ],
    [
      entry({ kind: 'grantRemoved', grant: { ...grant, role: 'viewer', domains: ['partner.io'] } }),
      'Removed the viewer grant to domain partner.io, on every chamber',
    ],
    [
      entry({
        kind: 'checkpoint',
        reason: 'periodic',
        state: { keys: { k1: key }, grants: { g1: grant, g2: { ...grant, id: 'g2' } } },
      }),
      'Checkpoint of 1 API key and 2 grants',
    ],
    // a kind a newer server writes is named as it is
    [entry({ kind: 'roleCreated' as AccessLogEntry['kind'] }), 'roleCreated'],
  ];
  for (const [e, want] of cases) assert.equal(describeEntry(e), want);
});

test('describeGrant names whom a grant matches, and where', () => {
  assert.equal(
    describeGrant({ emails: ['a@example.com'], domains: ['example.com'], githubOrgs: ['acme'], groups: ['okta:eng'] }),
    'a@example.com, domain example.com, GitHub organization acme, group okta:eng, on every chamber'
  );
  assert.equal(
    describeGrant({ domains: ['example.com'], paths: ['/prod/', '/dev/'] }),
    'domain example.com, on /prod/, /dev/'
  );
});

test('describeProvider lists only the settings a provider has', () => {
  assert.equal(describeProvider({ name: 'github', type: 'github' }), 'github (github)');
  assert.equal(
    describeProvider({
      name: 'corp',
      type: 'oidc',
      hostedDomains: ['example.com'],
      authoritativeDomains: ['example.com'],
    }),
    'corp (oidc), hosted domains example.com, authoritative domains example.com'
  );
});
