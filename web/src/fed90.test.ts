// Ticket #90: the federation-settings UX batch — standby spoke (role saves
// alone), the required hub federation name (prefill-on-switch + required
// guard), and the peering listener link with an optional partner URL. No DOM
// harness here (node --test only), so the wiring is source-pinned (the
// hardening.test.ts pattern) and the name generator is tested for real.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { suggestFedName } from './fedNameSuggest.ts';

const src = (rel: string) => readFileSync(new URL(rel, import.meta.url), 'utf8');

// ---------- the friendly name suggestion ----------

test('#90 suggestFedName is an editable adjective-animal-nn slug', () => {
  // Injected rand pins every pick: index 0 of each list, nn = 01.
  assert.equal(suggestFedName(() => 0), 'amber-otter-01');
  // A rand of ~1 lands on the last adjective/animal and nn 99 (never 100).
  assert.match(suggestFedName(() => 0.999999), /^[a-z]+-[a-z]+-99$/);
  // The default generator: shape + bound, every call.
  for (let i = 0; i < 50; i++) {
    assert.match(suggestFedName(), /^[a-z]+-[a-z]+-\d\d$/, 'lowercase slug, two-digit suffix');
  }
});

// ---------- required fed name for hub: the form guard ----------

test('#90 the fed-name field is required and the switch pre-fills a suggestion', () => {
  const fed = src('./pages/AdminFederation.tsx');
  // The input carries the browser-level guard (the server 400 is the backstop).
  // Pinned on the INPUT element, not the label: the label says "required" in
  // prose, and prose is not a guard.
  const from = fed.indexOf('maxLength={FED_NAME_MAX_LEN}');
  const inputTag = fed.slice(from, fed.indexOf('/>', from));
  assert.ok(from > 0 && inputTag.length > 0, 'the hub name input exists');
  assert.match(inputTag, /^\s*required\s*$/m, 'the hub name input carries the required attribute');
  // Switching the role select to hub with an empty name pre-fills the
  // suggestion — the operator accepts or overwrites, never faces a dead Save.
  assert.match(fed, /import \{ suggestFedName \} from '\.\.\/fedNameSuggest'/);
  assert.match(
    fed,
    /if \(next === 'hub' && curName\.trim\(\) === ''\) \{\s*setFedName\(suggestFedName\(\)\);/,
    'the prefill fires only on the switch to hub AND only over an empty name',
  );
});

// ---------- standby spoke: the form says so ----------

test('#90 the spoke form saves the role alone — no add-a-hub-first demand', () => {
  const fed = src('./pages/AdminFederation.tsx');
  // The old wording told the operator to add a hub BEFORE saving the role;
  // the standby spoke makes that order legal, so the sentence must be gone.
  assert.doesNotMatch(fed, /add at least one before\s+saving the role/);
  assert.match(fed, /Save the role on its own/, 'the spoke hint names the save-alone path');
  // The zero-connections empty state is an explicit next step, not a complaint.
  assert.match(fed, /This spoke has no hub connections yet — add one below/);
  // No cross-card save dependency: a draft role announces itself, and the
  // hint says the connections card saves on its own in any order.
  assert.match(
    fed,
    /\{dirty && \(\s*<p className="dim" role="status">\s*Unsaved role change/,
    'the role card shows a live unsaved-change indicator',
  );
  assert.match(fed, /saves on its own, before or after this one/);
});

// ---------- peering drawer: the PERSISTED role owns it, not the draft ----------

test('#90 the Peering drawer follows the persisted role, not the draft select', () => {
  const fed = src('./pages/AdminFederation.tsx');
  // A draft "hub" on a box that is not one server-side must not open a
  // server surface it does not have: the button gate reads persistedRole…
  assert.match(fed, /\{persistedRole === 'hub' && \(\s*<button className="btn" onClick=\{\(\) => setPeeringOpen\(true\)\}>/);
  assert.doesNotMatch(fed, /\{curRole === 'hub' && \(\s*<button[^>]*setPeeringOpen/, 'the draft select must not gate the peering mount');
  // …and an open drawer does not outlive the role: the flag clears when the
  // persisted role moves away from hub.
  assert.match(
    fed,
    /useEffect\(\(\) => \{\s*if \(persistedRole !== 'hub'\) setPeeringOpen\(false\);\s*\}, \[persistedRole\]\)/,
    'the drawer closes when the persisted role changes away from hub',
  );
});

// ---------- legacy hub with an empty name gets the suggestion too ----------

test('#90 a hub that LOADED with an empty name gets the seeded suggestion', () => {
  const fed = src('./pages/AdminFederation.tsx');
  // The switch-to-hub prefill cannot help a hub saved before the required-name
  // rule: its role already IS hub, so the seed rides the settings load —
  // guarded on the untouched field (fedName still null) so a hand-cleared
  // input stays cleared.
  assert.match(
    fed,
    /if \(persistedRole === 'hub' && cur && \(cur\.fed_name \?\? ''\) === '' && fedName === null\) \{\s*setFedName\(suggestFedName\(\)\);/,
    'the seed fires only for a persisted hub with an empty stored name and an untouched field',
  );
});

// ---------- peering: partner_url optional for a listener link ----------

test('#90 the link Create enables without a URL for a listener, not for a dialer', () => {
  const peering = src('./components/PeeringSection.tsx');
  // The submit guard: name always, URL only when this side dials.
  assert.match(
    peering,
    /disabled=\{busy \|\| !name\.trim\(\) \|\| \(direction === 'dialer' && !url\.trim\(\)\)\}/,
    'Create enables for a listener with no partner URL; a dialer still needs one',
  );
  // The hint appears under the field exactly when listener is selected.
  assert.match(peering, /\{direction === 'listener' && \(/);
  assert.match(peering, /Optional — needed only for probing the partner side/);
  // The list shows an empty partner_url honestly (an em dash, not a blank cell).
  assert.match(peering, /\{l\.partner_url \|\| <span/);
});
