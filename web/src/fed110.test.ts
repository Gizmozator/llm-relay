// Ticket #110: the spoke's Add-hub modal was password-manager bait (the hub URL
// got saved as a "username", the pasted fed- token as a "password"), and after
// Add it echoed the token back in a "copy this now — shown once" modal that made
// no sense for this direction: the token was minted on the HUB and pasted in, so
// the spoke already holds it and there is nothing to copy. Fix: autocomplete
// hygiene on both inputs, and the copy-once echo dropped from the add path (the
// hub-side rotate modal is a separate, legitimate copy-once flow and stays).
// No DOM harness here (node --test only), so the wiring is source-pinned (the
// fed90.test.ts pattern).
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

const src = (rel: string) => readFileSync(new URL(rel, import.meta.url), 'utf8');

// Extract the <input …/> tag whose attributes contain `needle` (a value binding
// that names the field uniquely). Attribute order is not pinned, so we grab the
// whole self-closing tag around the binding rather than a fixed attribute order.
function inputTag(source: string, needle: string): string {
  const at = source.indexOf(needle);
  assert.ok(at >= 0, `no input binds ${needle}`);
  const start = source.lastIndexOf('<input', at);
  const end = source.indexOf('/>', at);
  assert.ok(start >= 0 && end > at, `input tag for ${needle} is well-formed`);
  return source.slice(start, end);
}

// ---------- (1) autocomplete hygiene on the two credential-attracting inputs ----------

test('#110 the fed_token secret field uses new-password (not the ignored off)', () => {
  const fed = src('./pages/AdminFederation.tsx');
  const token = inputTag(fed, 'value={connModal.fed_token}');
  // new-password is the lever password managers honour: it marks the field a NEW
  // credential, suppressing the "save for this site?" offer that "off" cannot.
  assert.match(token, /autoComplete="new-password"/);
  // The old value was the widely-ignored "off" — pin that it is gone here.
  assert.doesNotMatch(token, /autoComplete="off"/);
  // Still a masked password field.
  assert.match(token, /type="password"/);
});

test('#110 the hub_url field carries a non-credential autocomplete token', () => {
  const fed = src('./pages/AdminFederation.tsx');
  const url = inputTag(fed, 'value={connModal.hub_url}');
  // "off" is the repo's idiom for a non-credential field (Login.tsx, Users.tsx);
  // it stops the URL reading as a username when paired with new-password on the
  // secret. Best-effort on its own — see the report's research note.
  assert.match(url, /autoComplete="off"/);
});

// ---------- (2) the copy-once echo is gone from the spoke add path ----------

test('#110 the add-hub success path no longer echoes the token in a modal', () => {
  const fed = src('./pages/AdminFederation.tsx');
  // The whole issued-token echo is gone: no state, no setter, no modal.
  assert.doesNotMatch(fed, /issuedToken/, 'the issued-token echo state is gone');
  assert.doesNotMatch(fed, /r\.fed_token/, 'the create handler no longer reads an echoed token');
  // The copy-once wording that belonged to the add path is gone.
  assert.doesNotMatch(fed, /Copy this token now/, 'the copy-once banner is gone');
  assert.doesNotMatch(fed, /Hub token stored/, 'the add-path modal title is gone');
  // The add still confirms with a plain success toast.
  assert.match(fed, /Hub connection added\./, 'a plain success toast confirms the add');
});

test('#110 the hub-side rotate copy-once modal is untouched (not over-deleted)', () => {
  const fed = src('./pages/AdminFederation.tsx');
  // The hub's rotate flow legitimately shows a fresh token once — that modal
  // (rotateToken + CopyField) must survive the spoke-echo removal.
  assert.match(fed, /const \[rotateToken, setRotateToken\] = useState/);
  assert.match(fed, /Token rotated —/, 'the rotate modal title stays');
  assert.match(fed, /CopyField value=\{rotateToken\.token\}/, 'the rotate modal still copies the token');
});
