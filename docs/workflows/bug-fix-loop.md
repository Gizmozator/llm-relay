# Bug fix loop — llm-relay

Automated end-to-end fixing of Gitea `bug` issues lives in the
**`gitea-bug-fixer` skill** (`~/.agents/skills/gitea-bug-fixer/SKILL.md`).
Trigger it with "fix all gitea bugs" in this repo. This file records the
project-local shape of that loop.

```
list open bug issues → oldest first → worker fixes → reviewer reviews
  → APPROVE: commit "Fix: <summary> (#N)" + comment + close
  → CHANGES_REQUESTED: findings back to worker (max 3 rounds)
  → blocked: stash, comment on the issue, leave it open
```

## Gitea address

The Gitea host and `owner/repo` are never hardcoded here — read them from
`REGISTRY` in `local.mk` (gitignored). Its value is the Gitea repo URL, e.g.
`gitea.example.fi/you/llm-relay`: the **host** is the first path segment and the
**`owner/repo`** the last two. The Gitea MCP server is configured against that
host; pass the derived `owner` and `repo` to its tools.

## Project-local rules

1. **Label:** bugs carry the `bug` label on Gitea (read them with the Gitea MCP
   `label_read` tool against the derived `owner/repo`).
2. **One bug at a time.** A single `worker` writes this tree; the commit (or
   stash) happens before the next bug starts.
3. **Commit subject:** `Fix: <one-line summary> (#N)` — the `(#N)` is what links
   the commit to the issue in Gitea.
4. **Never close before the commit exists.** Comment first, then close.
5. **Tests:** the fix must keep `make ci` green, and a bug fix ships a regression
   test for the broken behaviour whenever the code is testable.
6. **Docs:** observable behaviour changed → the `AGENTS.md` update rule applies
   in this same commit.
7. **New defects found on the way** → new `bug` tickets after dedupe, never
   drive-by fixes in this commit.

## Manual (single issue, no skill)

Use the **Gitea MCP** tools (not `tea`), against the `owner/repo` derived from
`REGISTRY` in `local.mk`:

1. `list_issues` — open issues carrying the `bug` label, oldest first.
2. `issue_read` (details) — read the issue body; if it is large, save it to
   `~/.cache/llm-relay/issue-N.txt` and work from the file (keep bulk out of context).
3. `issue_read` (comments) — read the existing comments for prior context and analysis.
4. → worker fixes from that file → reviewer reviews the diff file → commit.
5. `issue_write` — add a comment `Fixed in <sha> — <summary>.`, then close the issue.
