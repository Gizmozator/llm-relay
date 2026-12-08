# User guide

One page per feature. This is the operator/user-facing guide; developer
runbooks live in `docs/workflows/`, the HTTP surface in `../api-contract.md`.

| page | covers |
|---|---|
| [dashboard.md](dashboard.md) | live dashboard, History + CSV export, Agent API, draining |
| [chat.md](chat.md) | chat page: backend testing, key attribution, diagnostics |
| [signup.md](signup.md) | invite-only signup, renaming an account |
| [sessions.md](sessions.md) | login sessions, remember-me, session revocation |
| [api-keys.md](api-keys.md) | `sk-` API keys: creating, revoking, deleting, what a retired key keeps |
| [backends.md](backends.md) | self-service backends (My backends) |
| [models.md](models.md) | benchmark, price calculator, output limits, aliases, status column |
| [model-groups.md](model-groups.md) | model groups, provider pools, visibility |
| [federation.md](federation.md) | hub/spoke, naming, sharing, price gate, security |
| [fairness.md](fairness.md) | fairness ledger, red limit, Fed performance |
| [tls.md](tls.md) | TLS for machine channels |
| [remote-backends.md](remote-backends.md) | remote backends + edge proxy mode |
| [notices.md](notices.md) | user-facing notices |
| [audit-log.md](audit-log.md) | audit log |
| [privacy.md](privacy.md) | what the relay records, and the trust model |
| [retention.md](retention.md) | usage data retention |
| [abuse-protection.md](abuse-protection.md) | rate limits, admission queue |
| [upstreams.md](upstreams.md) | supported upstream dialects |
| [configuration.md](configuration.md) | every environment variable |
| [deployment.md](deployment.md) | container deployment, releases, update check, SQLite durability, common tasks |
