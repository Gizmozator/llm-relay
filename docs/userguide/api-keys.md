# API keys

**My keys** is where every user mints the `sk-` keys their apps use: one key per
app or machine, each with a name of your own choosing (`laptop`, `home-server`).
The full key is shown **once**, at creation — the relay stores only its SHA-256
hash, so a lost key is minted anew, never recovered. The same keys authenticate
the [chat page](chat.md) and the [Agent API](dashboard.md#agent-api), and they
are what the usage pages group by.

## Revoking

**Revoke** on a live key takes it out of service: the relay refuses it on the
next request, and the row stays in the list marked *revoked* with the moment it
was retired. A request already running when you revoke is not interrupted — it
finishes and is metered like any other. Revoking is the normal end of a key's
life and it is reversible in one direction only — there is no un-revoke, only a
new key.

## The list stays readable

Revoked keys sort **below** the live ones (each group keeps creation order), and
they are **hidden by default**: the list is your working set, so a key you
retired last year does not push the live ones down. Nothing disappears silently
— the panel carries a **Show revoked (N)** control whenever any revoked key
exists, and an account whose keys are all revoked says so instead of showing an
empty table.

## Deleting a key for good

**Delete** removes the key row itself, and it is offered only on a key that is
**already revoked** and has **not recorded any usage**. A key that has already
recorded usage cannot be deleted: usage rows point at a key by id and resolve
its name from that row, so deleting it would blank its name in every request it
served — the `(deleted key)` shape the History page would show you instead of a
key you once had. Keeping the row is also what lets you still filter History by a
key you no longer use. So a served key has no Delete button; its row says
**kept for usage history** and the API answers a delete attempt with
`409 key has usage history — it can be revoked, not deleted`.

The server enforces the same order the page does: a **live** key is refused too,
with `409 key is still active — revoke it first, then delete it`.

**One window this cannot close.** Usage is recorded *after* a response ends, so a
request still in flight when you delete can record its row afterwards — and that
row will name a key that is no longer there, showing as `(deleted key)` in
History. Revoking first is what keeps that window small (nothing new
authenticates against a revoked key), but a stream already running at revoke time
can still land its row after the delete.

One more consequence worth knowing:

- **The verdict follows the usage log, not the key.** Usage rows older than the
  [retention window](retention.md) are gone, so a long-retired key can become
  deletable once its history has aged out, even though it was used.
