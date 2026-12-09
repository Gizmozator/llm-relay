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

// #227 C.276: the relay root is operator-configured text that lands in curl
// snippets operators paste into THEIR shells. Unquoted, metacharacters in it
// ($(…), backticks, ;, quotes) execute there — command injection via a
// config value. The snippets must carry the root as a POSIX single-quoted
// literal: wrapped in '…', every embedded ' closed-escaped-reopened as '\''.
// The fixture root is deliberately hostile but generic (example.fi only).
const META_ROOT = `https://relay.example.fi/a';echo pwned #`;

/** Independent re-derivation of the POSIX quoting contract (not the app's
 *  code path): wrap in single quotes, each embedded ' becomes '\''. */
function posixQuote(u: string): string {
  return `'${u.split("'").join("'\\''")}'`;
}

test('a metacharacter relay root rides the curl snippets as a quoted literal', () => {
  const s = agentSnippets(META_ROOT);
  const util = posixQuote(`${META_ROOT}/v1/utilization`);
  const models = posixQuote(`${META_ROOT}/v1/models`);
  const chat = posixQuote(`${META_ROOT}/v1/chat/completions`);

  // Full-shape equality on one snippet pins the whole line, quoting included.
  assert.equal(
    s.utilizationCurl,
    'curl -s ' + util + ' \\' + '\n' + '  -H "' + AUTH_HEADER + '"',
  );
  assert.ok(s.modelsCurl.includes(models), `models curl lacks the quoted URL: ${s.modelsCurl}`);
  assert.ok(s.chatCurl.includes(chat), `chat curl lacks the quoted URL: ${s.chatCurl}`);

  for (const curl of [s.utilizationCurl, s.modelsCurl, s.chatCurl]) {
    // The injection payload appears exactly once, and always in escaped form
    // (preceded by the '\''+'; that terminates-and-reopens the literal) —
    // never as live shell syntax.
    const idx = curl.indexOf('echo pwned');
    assert.ok(idx > 0, `payload missing from snippet: ${curl}`);
    assert.equal(curl.lastIndexOf('echo pwned'), idx, `payload duplicated: ${curl}`);
    assert.ok(
      curl.slice(0, idx).endsWith("'\\'';"),
      `payload not inside an escaped quote: ${curl}`,
    );
    // And the raw unquoted form must not appear anywhere.
    for (const url of [
      `${META_ROOT}/v1/utilization`,
      `${META_ROOT}/v1/models`,
      `${META_ROOT}/v1/chat/completions`,
    ]) {
      assert.ok(!curl.includes(' ' + url), `unquoted URL interpolation: ${curl}`);
    }
  }

  // Non-shell contexts stay UNQUOTED: the MCP config is JSON (a backslash-
  // quote mess there would be a different bug), guideUrl is a markdown link.
  const parsed = JSON.parse(s.mcpConfig) as {
    mcpServers: { 'llm-relay': { url: string } };
  };
  assert.equal(parsed.mcpServers['llm-relay'].url, `${META_ROOT}/mcp`);
  assert.equal(s.guideUrl, `${META_ROOT}/v1/agent-guide`);
});

