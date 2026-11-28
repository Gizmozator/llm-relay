// The Agent guide snippets are pasted by users and agents, so their shape is
// a contract, not a rendering detail (#50 ocr): the MCP config is a header
// MAP (value only), the curl lines are header LINES (name + value). Feeding
// the line to the map produced "Authorization": "Authorization: Bearer …"
// and every call came back 401.
import test from 'node:test';
import assert from 'node:assert/strict';
import { agentSnippets } from './agentSnippets.ts';
import { AUTH_HEADER, AUTH_VALUE, KEY_PLACEHOLDER } from './relayurl.ts';

const RELAY = 'https://relay.example.fi';

test('the auth spellings differ by exactly the header name', () => {
  assert.equal(AUTH_VALUE, `Bearer ${KEY_PLACEHOLDER}`);
  assert.equal(AUTH_HEADER, `Authorization: ${AUTH_VALUE}`);
});

test('MCP config carries the header VALUE, with no duplicated prefix', () => {
  const s = agentSnippets(RELAY);
  const parsed = JSON.parse(s.mcpConfig) as {
    mcpServers: { 'llm-relay': { type: string; url: string; headers: Record<string, string> } };
  };
  const entry = parsed.mcpServers['llm-relay'];
  assert.equal(entry.type, 'http');
  assert.equal(entry.url, `${RELAY}/mcp`);
  assert.deepEqual(entry.headers, { Authorization: `Bearer ${KEY_PLACEHOLDER}` });
  // The regression itself: the value must never repeat the header name.
  for (const [name, value] of Object.entries(entry.headers)) {
    assert.ok(
      !value.startsWith(`${name}:`),
      `header ${name} repeats its own name: ${value}`,
    );
  }
});

test('curl snippets pass the whole header line to -H', () => {
  const s = agentSnippets(RELAY);
  for (const curl of [s.utilizationCurl, s.modelsCurl, s.chatCurl]) {
    assert.match(curl, new RegExp(`-H "${AUTH_HEADER.replace(/[/\\^$*+?.()|[\]{}]/g, '\\$&')}"`));
  }
});

test('endpoint URLs are built off the public root, trailing slashes trimmed', () => {
  const s = agentSnippets(`${RELAY}///`);
  assert.equal(s.guideUrl, `${RELAY}/v1/agent-guide`);
  assert.match(s.utilizationCurl, new RegExp(`${RELAY}/v1/utilization`));
  assert.match(s.chatCurl, new RegExp(`${RELAY}/v1/chat/completions`));
});

test('no public URL configured ⇒ every snippet is empty', () => {
  for (const value of ['', undefined, null]) {
    const s = agentSnippets(value);
    assert.deepEqual(s, {
      guideUrl: '',
      mcpConfig: '',
      utilizationCurl: '',
      modelsCurl: '',
      chatCurl: '',
    });
  }
});
