# Conventions — llm-relay

## Remotes and addresses

| what | value |
|---|---|
| Gitea owner/repo | `you/llm-relay` (last two path segments of `REGISTRY` in `local.mk`) |
| GitHub (public mirror) | `https://github.com/Gizmozator/llm-relay` |

The git remote points at the owner's Gitea instance (host varies per network);
`tea` talks to the API URL from `~/.config/tea/config.yml`. When parsing a remote
URL for `owner/repo`, ignore the host and take the last two path segments.

## Commits

```
Fix:  handle nil pointer in auth middleware (#12)
Feat: add CSV export to the reports page (#31)
Chore: bump Go to 1.26 and refresh deps
Docs: document the /api/v1/health endpoint
```

- Imperative, one line, ≤ 72 chars, issue ref in parentheses when there is one.
- Body only when the *why* is not obvious from the subject. No changelog-style
  essays — the diff says what, the body says why.
- Stage explicit paths (`git add <file>`). Never `git add -A` / `git add .`:
  unrelated files must not ride along.
- Never commit secrets, `.env`, local scratch files, or agent caches.

## Branches

- `main` is the working trunk; small, reviewed changes go straight to it.
- Long-running or risky work: `feature/<slug>`, `fix/<slug>`, merged back by PR
  once green.
- Never force-push `main`.

## Issues (Gitea via `tea`)

All issue operations go through the **`gitea-issues` skill** (commands, output
projection, retry policy, dedupe + ticket filing). Two local habits worth
repeating here: keep issue bodies in files (never re-sent through context), and
redirect the output of writes — `tea` echoes whole bodies back.

## Vendored CSS (`web/src/base.css`)

`web/src/base.css` is fetched from the base-styles repo by `make css` (which
`make web` depends on) and committed. It stays **pristine** — byte-for-byte the
fetched payload (upstream file + the provenance scrub the target itself applies)
with **no hand edits** — because a re-fetch overwrites the file and loses
anything hand-written in it without a trace. #141's `min-height: 100dvh` patch
sat inside it and was silently dropped by a `make css` rebuild; #156 fixed the
process, not just the file.

- Local tweaks to the design-system core go in **`web/src/base-overrides.css`**,
  which `make css` never touches. `main.tsx` imports
  `base.css → base-overrides.css → styles.css`, so an override beats base.css by
  source order at the same specificity (keep selectors at base.css's own
  specificity — never `!important`), while the dashboard's own `styles.css`
  still overrides both.
- `make css` on an up-to-date tree is a **no-op**. When the fetched file differs
  from the committed copy it **refuses** and prints the diff: either a hand edit
  crept into base.css (move it to `base-overrides.css`), or upstream changed on
  purpose — then re-run `make css CSS_ACCEPT_DIFF=1`, review the diff, commit.
- `web/src/vendoredcss156.test.ts` pins all of it: the digest of the pristine
  vendored file, the override's home and import order, the cascade outcome, that
  the shipped `web/dist` bundle keeps the `vh` fallback before the `dvh` override,
  and that the `css` target still compares before it writes (the digest pin alone
  cannot tell a guard that was deleted from a tree that happens to be clean).
- Any change under `web/src` (including these stylesheets) needs `web/dist`
  rebuilt and committed — `make ci`'s `web-fresh` gate diffs the bundle against
  a fresh `npm run build`.

## Doc updates

One rule, stated once in `AGENTS.md` §Update rule — behaviour/interface/config/
workflow changes update `README.md`, `AGENTS.md` and the affected
`docs/workflows/*.md` in the same commit.

## Local scratch

Machine-local artifacts go to `~/.cache/llm-relay/` (diffs for review, issue
dumps, logs) — never inside the repo. The repo stays cloneable and clean.
