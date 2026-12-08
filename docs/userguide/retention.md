# Data retention

`usage_log` is the only table retention bounds — `audit_log` is append-only by
design and grows forever ([audit-log.md](../workflows/audit-log.md)). The admin
**Settings** page has a **Usage data retention** control: keep forever (the
default — upgrading never deletes history silently) or a window of 30 to 730
days. Rows older than the window are deleted by a background pass at startup and
once a day, in small batches so each delete stays a short transaction (a
single big `DELETE` would stall the write path on the small deployment
this relay targets). Lowering the window on the Settings page applies
immediately for the first batch; a larger backlog drains over the following
daily passes. The database file keeps freed pages for reuse — the file does
not shrink, it just stops growing from usage rows; `audit_log` keeps adding
its own slow trickle on top, whatever the window is.
