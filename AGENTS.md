# llm-relay

OpenAI-compatible relay for local LLMs: per-key token metering, pricing and a cost dashboard (Go + SQLite, Docker)

**Stack:** Go · **Web service:** yes · **Entry points:** `make`

## Update rule

Any change that alters behaviour, interfaces, config, or workflow must update these
**in the same commit**:

1. `README.md` / `docs/userguide/` — anything a user or operator would need to
   know (README = feature showcase + pointers; the per-feature detail lives in
   `docs/userguide/<feature>.md`).
2. `AGENTS.md` — only if the rules, layout, or entry points below changed.
3. `docs/workflows/*.md` — the runbook that describes the changed process.

A change that leaves the docs describing the old behaviour is not finished.

## Public repo — no private info

This repo is published to GitHub (`github` remote, `github.com/Gizmozator/llm-relay`,
**public**). Nothing homelab-specific or personal may enter it: no home hostnames,
domains or IPs (`*.rantaeskola.fi` subdomains, `10.0.1.x`, …), usernames,
emails, tokens or real deployment URLs — in code, docs, screenshots or commit
messages. There are **no exceptions**: the maintainer's private registry and style
host are never committed. Use generic examples (`relay.example.fi`) in docs and
overridable placeholders in config. The maintainer's own registry/style host lives
in the gitignored `local.mk` (and `.env`), so `make docker-release` and `make css`
work locally without the host ever entering the repo. The maintainer's name in the
`LICENSE` and `NOTICE` files is the one intentional personal-name exception. Plan docs use
`**Owner:** maintainer`, never a personal name. The **git author/committer trailer is
exempt**: the maintainer's address there is already public on the GitHub profile, and
history is not rewritten for it — reviewers should not flag it. Before pushing, scan the diff's
added lines (AGENTS.md is excluded — it names the patterns):

```bash
git fetch github && git diff github/main -- ':!AGENTS.md' \
  | grep -iP '^\+.*(\brantaeskola\.fi|10\.0\.1\.)'
```

## Read on demand

Detail lives in `docs/` — read the one file you need, never the whole folder:

| I want to know… | read |
|---|---|
| how changes get reviewed | `docs/workflows/review-protocol.md` |
| how bugs get fixed here | `docs/workflows/bug-fix-loop.md` |
| how features get built here | `docs/workflows/feature-dev-loop.md` |
| commit / branch / issue conventions | `docs/workflows/conventions.md` |
| what is being built now | newest file in `docs/plans/` |
| how to run / deploy it | `docs/userguide/deployment.md` + `make` |
| how a feature works (user view) | `docs/userguide/README.md` (index) |
| server modes, listeners, env matrix | `docs/workflows/server-modes.md` |
| federation (hub/spoke, materialization) | `docs/workflows/federation.md` |
| hub↔hub peering (org links, share lists, depth cap) | `docs/workflows/peering.md` |
| tunnels (fed/remote channels, TLS pinning) | `docs/workflows/tunnels.md` |
| rate limits, fairness ledger, red limit, selection | `docs/workflows/fairness.md` |
| model groups & routing | `docs/workflows/model-groups.md` |
| how discovery detects modalities / add a new engine shape | `docs/workflows/modality-detection.md` |
| usage recording & retention | `docs/workflows/usage-and-retention.md` |
| audit log | `docs/workflows/audit-log.md` |

## Verify before commit

`make ci` passes, then the `reviewer` subagent returns `VERDICT: APPROVE` (full
gate: `docs/workflows/review-protocol.md`). Never commit on "it looked fine".
`make ci` races only the packages whose tests share mutable state across
goroutines (fed/admission/proxy/remote/store/ratelimit);
`make ci-full-race` sweeps every package under `-race` — run it nightly and
before releases.

## Releases

We are pre-1.0: **1.0.0 is reserved for leaving beta**, never spent on
features. Until then the minor digit carries feature signal:

- **0.0.x (patch) by default** — fixes, refinements, docs, internal work, and
  features that add no new public surface.
- **0.1.0 (minor)** when the release contains any of: a **new public API
  surface** (new `/v1` endpoints or modalities, new pricing dimensions), a
  **federation protocol change** (new frame types or routes, handshake,
  materialization), or a **hub↔spoke compatibility break** (anything that
  forces a spoke/hub upgrade pairing).

The minor bar is "a client, spoke, or operator gains something they can use"
— not "the diff felt big". When unsure, it is a patch. Owner may override
either case explicitly. Run `make ci-full-race` before any release.

**CHANGELOG.md**: every commit that changes behavior adds **one line** describing
what changed, inserted at the **top of the `## Unreleased` section** (reference
the ticket, e.g. `(#52)`). Doc-only/test-only commits skip it. When a release is
cut, rename `## Unreleased` to `## vX.X.X — YYYY-MM-DD` and start a fresh empty
`## Unreleased` above it — so a release is exactly one version header with all
its lines under it.

**Images**: `make docker-release` publishes the Gitea registry image; pushing a
`v*` tag to the GitHub mirror also publishes `ghcr.io/gizmozator/llm-relay`
(multi-arch, `.github/workflows/release.yml` — fires on tags and manual
dispatch only, never on branch pushes).

## Current work

Newest plan in `docs/plans/`. When you finish or change scope, update that plan
file and add a dated entry to its Changelog section.
