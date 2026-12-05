# Audit log

Append-only trail of state changes + machine events. Code: `store/audit.go` (table surface), `api/audit.go` (write helpers + read endpoint).

## Contract

`audit_log {id, ts UTC RFC3339, actor, action "<category>.<verb>", target, detail}`. **Append-only: no update/delete function exists anywhere.** Actor = username **snapshot at write time** — rename/delete cannot rewrite history; vanished JWT subject → `user#<id>`; machine events → `system`. Detail never carries secrets (tokens shown as label/`#id`). Insert failure is logged (`AUDIT: insert …`) and never fails the mutation it records. Not covered by usage retention — grows unbounded.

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
