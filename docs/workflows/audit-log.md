# Audit log

Append-only trail of state changes + machine events. Code: `store/audit.go` (table surface), `api/audit.go` (write helpers + read endpoint).

## Contract

`audit_log {id, ts UTC RFC3339, actor, action "<category>.<verb>", target, detail}`. **Append-only: no update/delete function exists anywhere.** Actor = username **snapshot at write time** — rename/delete cannot rewrite history; vanished JWT subject → `user#<id>`; machine events → `system`. Detail never carries secrets (tokens shown as label/`#id`). Insert failure is logged (`AUDIT: insert …`) and never fails the mutation it records. Not covered by usage retention — it grows without bound, **by design** ([below](#growth-and-query-cost--intended-not-debt-186)).

## Write paths

`s.audit(claims,…)` (JWT actor) · `s.auditSystem(…)` (no human: channel events) · `s.auditAs(name,…)` (no JWT yet: signup). Every mutation handler calls one after success.

## Action catalog

| category | actions |
|---|---|
| user | `user.create` `user.update` `user.rename` `user.delete` `user.signout` `user.self.update` `user.self.password` `user.self.rename` |
| backend | `backend.create/update/delete` `backend.models.add` `backend.remote.create/rotate` |
| model | `model.update` `model.benchmark` `model.delete` |
| group | `group.create/update/delete` |
| settings | `settings.update` (currency/retention/version_warn) |
| tls | `tls.generate` `tls.delete` |
| peer/federation | `peer.create/rotate/delete/update` `federation.update` `federation.redlimit` `hubconn.create/update/delete` |
| invite | `invite.create/revoke/use` |
| notice | `notice.create` `notice.update` `notice.delete` `notice.retire` (auto-retire at the 10-active cap) |
| system (machine) | `fed.peer.connect/disconnect` `fed.hub.connect/disconnect` `remote.backend.connect/disconnect` |

## Read

`GET /api/admin/audit` (admin-only, read-only — no write endpoint): params `category` (action prefix, e.g. `backend`), `actor` (exact), `q` (case-insensitive substring of actor/action/target/detail), `page` (1-based), `page_size` (def 50, max 500). Response `{entries:[{id,ts,actor,action,target,detail}], total, page, page_size}`, newest first. Dashboard: Audit page.

## Growth and query cost — intended, not debt (#186)

**`audit_log` grows without bound, and that is the decision, not an oversight.** The trail exists to be tamper-evidence: its whole value is that nobody — not an admin with a shell, not this program — can erase what was recorded. So there is no update path, no delete path and no retention knob at any layer: `store/audit.go` exposes insert + query, `api/audit.go` exposes the write helpers plus one read endpoint, and the retention setting bounds `usage_log` alone. Checked against the tree: no `UPDATE audit_log` or `DELETE FROM audit_log` statement exists anywhere, and the only audit route is `GET /api/admin/audit`. **No prune will be added** — deleting the compliance trail to reclaim disk would defeat the property the table exists for. Disk is the honest price of the guarantee, and rows land per state change and per machine-channel event, never per proxied request, so growth is slow by construction. If you reached this page from a performance audit and concluded the table needs a retention policy: this is the intended state, and the question is settled — it was raised as #186 and the maintainer decided it.

The `q` search is a **bounded admin-page scan, by design** — the cost is accepted, not overlooked. It is four `LIKE '%…%'` predicates (`actor`, `action`, `target`, `detail` in `store/audit.go`), and a leading wildcard cannot narrow a B-tree seek, so none of them uses an index: `EXPLAIN QUERY PLAN` for both the filtered `COUNT(*)` and the page query is a plain `SCAN audit_log`. The table's two indexes (`idx_audit_ts` on `ts DESC`, `idx_audit_action` on `action`) do not help `q`, and the exact-`actor` filter has no index either. An index cannot fix a leading-wildcard search, so none was added. What bounds the cost is the surface it sits behind:

- **one admin-only reader** — `QueryAudit` has exactly one caller, the admin-gated `GET /api/admin/audit`;
- **paged** — `page` is 1-based, `page_size` defaults to 50 and caps at 500 (larger is a `400`), and an offset at or past the filtered total returns an empty page instead of walking `OFFSET`;
- **the `COUNT(*)` that sizes every page is memoized** (since #42) — one COUNT per insert burst rather than one per page load, invalidated exactly on insert, and on every commit attempt of a tx that wrote audit rows — an apply-then-erroring COMMIT included (#257: the row is visible however the commit reports itself, so the memo must die with it).

SQLite's `case_sensitive_like` stays at its default (off), which is also why even the `category` prefix filter reads the covering index instead of seeking it. That is a narrow index read on a query that already runs on one admin page, so it is left alone too.
