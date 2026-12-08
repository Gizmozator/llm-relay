# Workflows — how work gets done in llm-relay

Runbooks. Read the one you need; do not read the folder.

Process runbooks:

| runbook | when |
|---|---|
| [review-protocol.md](review-protocol.md) | before every commit — how the `reviewer` subagent is used |
| [bug-fix-loop.md](bug-fix-loop.md) | fixing a reported bug (Gitea `bug` label) |
| [feature-dev-loop.md](feature-dev-loop.md) | building an enhancement / feature request |
| [remote-backend.md](remote-backend.md) | bringing up a remote-backend connector box and verifying it on the relay |
| [conventions.md](conventions.md) | commit messages, branches, issue references, doc updates |

Concept / operations runbooks (code-derived; read the one your task touches):

| runbook | covers |
|---|---|
| [server-modes.md](server-modes.md) | standalone/hub/spoke + headless modes, listeners, env matrix, boot order |
| [federation.md](federation.md) | hub/spoke roles, peers, hub connections, sharing rules, materialization, tunnel request path, stats |
| [tunnels.md](tunnels.md) | frame protocol, fed + remote channels, edge proxy, TLS certs & pinning, failure recovery |
| [fairness.md](fairness.md) | rate-limit tiers, login lockout, in-flight shed, red limit, fairness ledger, session affinity, backend selection |
| [model-groups.md](model-groups.md) | group schema, name ownership, resolution, HRW/least-loaded selection |
| [modality-detection.md](modality-detection.md) | how discovery detects a model's modalities, and how to add a new engine shape |
| [usage-and-retention.md](usage-and-retention.md) | usage recorder, retention purge, settings API |
| [audit-log.md](audit-log.md) | audit contract, action catalog, read API, why the table is never pruned |

## The invariant

Nothing lands unreviewed and nothing lands with stale docs.

```
plan (docs/plans/) → implement → make ci → reviewer subagent → commit → push
                                              ↑ CHANGES_REQUESTED loops back
```

## Agents used here

Agent roles, the slot budget and who owns git/Gitea writes: `~/.agents/AGENTS.md`.
In short — `worker` is the one writer; `scout`/`oracle`/`reviewer` are read-only;
the parent session owns every git and Gitea write.
