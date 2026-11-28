// Pins the brand fallback rule (see brand.ts): the hostname-as-brand design
// must not print a raw dev address as the product name (scan2 #8).
import test from 'node:test';
import assert from 'node:assert/strict';
import { brandForHost, isDevHost } from './brand.ts';

test('deployment hostnames become the brand', () => {
  assert.equal(brandForHost('relay.example.fi'), 'relay.example.fi');
  assert.equal(brandForHost('ai.internal.lan'), 'ai.internal.lan');
});

test('dev and address hosts fall back to the project name (#50)', () => {
  for (const h of ['', 'localhost', '127.0.0.1', '127.0.0.53', '0.0.0.0', '::', '::1', 'box.local']) {
    assert.ok(isDevHost(h), `${h} must read as a dev host`);
    assert.equal(brandForHost(h), 'llm-relay');
  }
});
