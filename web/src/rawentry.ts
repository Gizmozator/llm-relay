/**
 * Pure helpers behind the drawer's "Report wrong detection" modal (#132).
 *
 * The operator's problem is concrete: auto-detection (#129) guessed wrong,
 * and the only proof is the JSON the engine actually replied. The modal shows
 * that entry (store side: models.raw_entry) and hands the operator two ways
 * to report it: a Copy button for the JSON itself, and a link that opens the
 * project's issue tracker with the model and its detected pair already typed
 * in.
 *
 * Everything here is pure and DOM-free (same shape as updatecheck.ts) so the
 * rules are unit-testable: rawentry132.test.ts.
 *
 * The tracker address is NOT a frontend constant (#97 rule, extended): the
 * server derives it once in internal/updatecheck from the repo path its
 * checker polls and serves it as /api/version `issues_url`. Nothing in this
 * module — or anywhere in the bundle — may name the repo; a fork changes one
 * Go line and the rebuilt UI follows.
 */
import { safeHttpsUrl } from './updatecheck.ts';
import type { CatalogModel } from './api.ts';

/** The stored entry as the modal shows it: pretty-printed when it is real
 *  JSON, verbatim when it is not. A truncated entry (the store's bounded copy
 *  of an oversized engine entry) is NOT valid JSON, and a failed parse is the
 *  expected path there, not an error to surface — the operator wants the bytes
 *  either way, and the marker inside them says why they are incomplete. */
export function formatRawEntry(raw: string): string {
  try {
    return JSON.stringify(JSON.parse(raw), null, 2);
  } catch {
    return raw;
  }
}

/** The detected pair as one line, in the drawer's own wording — used by the
 *  modal's summary and by the prefilled issue, so the two cannot disagree
 *  about what was detected. */
export function modalityLabel(m: CatalogModel): string {
  const inMods = m.input_modalities?.join(', ') || '—';
  const outMods = m.output_modalities?.join(', ') || '—';
  const source = m.modalities_source === 'manual' ? 'manual' : 'detected';
  return `in ${inMods} · out ${outMods} · source ${source}`;
}

/** One prefilled issue: a title and a markdown body. Kept short on purpose —
 *  it rides a URL, and the raw entry deliberately does NOT (it can be
 *  kilobytes): the dialog's Copy button is how the JSON gets into the report
 *  verbatim, and the body says so. */
export interface IssueDraft {
  title: string;
  body: string;
}

/** Title cap: GitHub truncates a long title anyway, and an unbounded model
 *  name would balloon the URL for no benefit. */
const ISSUE_TITLE_MAX = 180;

/** The prefilled report for one model: names the model, the row it lives on,
 *  and exactly what was detected, so a maintainer can see the guess without
 *  asking. The trailing question is the actual ask — what the engine should
 *  have said — which only the operator knows. */
export function detectionIssue(m: CatalogModel): IssueDraft {
  const title = `Wrong modality detection: ${m.name} (${modalityLabel(m)})`;
  const body = [
    `Model: \`${m.name}\` (upstream \`${m.upstream_model}\`, backend \`${m.backend_name}\`)`,
    `Detected: ${modalityLabel(m)}`,
    '',
    'The engine’s raw `/v1/models` entry for this model is on my clipboard from the',
    'relay’s “Report wrong detection” dialog — pasting it below is the exact JSON',
    'the detector read.',
    '',
    '```json',
    '(paste the raw entry here)',
    '```',
    '',
    'Expected: (what this model actually accepts / produces)',
  ].join('\n');
  return {
    // Truncate over code points: .length counts UTF-16 units, so an emoji in
    // a model name could be cut mid-surrogate-pair and reach the issue form as
    // a replacement character (#141).
    title:
      Array.from(title).length > ISSUE_TITLE_MAX
        ? Array.from(title).slice(0, ISSUE_TITLE_MAX - 1).join('') + '…'
        : title,
    body,
  };
}

/** The prefilled new-issue link, or null when there is no usable tracker URL
 *  (older server, or a non-https value — the same hardening as the version
 *  banner's link, #97). The base is the served issues page; GitHub's form is
 *  `<issues>/new?title=…&body=…`, so the draft is appended as a query. */
export function issuesHref(issuesUrl: string | null | undefined, draft: IssueDraft): string | null {
  const base = safeHttpsUrl(issuesUrl);
  if (base === null) return null;
  const q = new URLSearchParams({ title: draft.title, body: draft.body });
  return `${base}/new?${q.toString()}`;
}
