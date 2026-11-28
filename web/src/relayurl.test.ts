// Pins the shared relay URL derivation (#50) — the three pages that copied
// it by hand now read it from here.
import test from 'node:test';
import assert from 'node:assert/strict';
import { apiBaseUrl, relayBase } from './relayurl.ts';

test('relayBase trims trailing slashes and tolerates an unset URL', () => {
  assert.equal(relayBase('https://relay.example.fi/'), 'https://relay.example.fi');
  assert.equal(relayBase('https://relay.example.fi///'), 'https://relay.example.fi');
  assert.equal(relayBase('https://relay.example.fi'), 'https://relay.example.fi');
  assert.equal(relayBase(undefined), '');
  assert.equal(relayBase(null), '');
});

test('apiBaseUrl appends /v1 only when a root exists', () => {
  assert.equal(apiBaseUrl('https://relay.example.fi/'), 'https://relay.example.fi/v1');
  assert.equal(apiBaseUrl(''), '');
  assert.equal(apiBaseUrl(undefined), '');
});
