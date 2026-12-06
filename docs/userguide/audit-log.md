# Audit log

The admin **Audit log** page is an append-only trail of every state change:
user account changes (create, update, self-edit, delete), settings and
federation config changes, backend and model changes (including benchmarks
and groups), peer server enrollment, and machine-channel events — spoke
connects/disconnects and remote-backend connects/disconnects, logged with
actor `system`. Each entry carries the time and the acting user's
**username as a snapshot**: renaming or deleting an account cannot rewrite
history (this is also why user deletion is safe for attribution). The API
exposes read only (`GET /api/admin/audit`, filterable by category, actor
and free text) — there is no modify or delete path anywhere, by design.
User deletion (`DELETE /api/admin/users/{id}`, the Users page **Delete**
button) removes the account and its API keys for good. What survives is the
**usage history**: those rows stay (the ledger has no FK to the account, so they
read back with a dangling owner id and show as an unknown user), and so do the
**key names** — every usage row carries its own copy of the name it was metered
under, so deleting an account no longer blanks the key column across its whole
history (#153). The self-service key delete is held to a stricter rule and refuses
any key the ledger still names (see [API keys](api-keys.md#deleting-a-key-for-good));
account deletion is not held to that rule. Owners of federation servers must hand
those off first.
