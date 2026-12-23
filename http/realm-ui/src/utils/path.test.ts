/// <reference types="node" />
// The Node types are for the tests only; the app itself runs in the browser.
import { test } from 'vitest';
import assert from 'node:assert/strict';
import { decodePath, encodePath, ancestorsOf, nameOf } from './path.ts';

test('chamber paths survive the URL', () => {
  for (const path of ['/', '/prod/web/', '/prod/https:evil.example/', '/a?b/#c/', '/a new one/', '/100%/', '/café/']) {
    const encoded = encodePath(path);
    assert.ok(!/[?#: ]/.test(encoded), `${encoded} keeps characters that change the URL's meaning`);
    assert.equal(decodePath(encoded), path);
  }
});

test('a malformed escape is left as it is', () => {
  assert.equal(decodePath('/a%zz/b%20c/'), '/a%zz/b c/');
});

test('ancestorsOf lists every ancestor, nearest first', () => {
  assert.deepEqual(ancestorsOf('/a/b/c/'), ['/a/b/', '/a/', '/']);
  assert.deepEqual(ancestorsOf('/a/'), ['/']);
  assert.deepEqual(ancestorsOf('/'), []);
});

test('nameOf is the last name of a path, and / for the root', () => {
  assert.deepEqual(['/prod/eu/', '/prod/', '/'].map(nameOf), ['eu', 'prod', '/']);
});
