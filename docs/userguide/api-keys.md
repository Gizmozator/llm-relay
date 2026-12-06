# API keys

**My keys** is where every user mints the `sk-` keys their apps use: one key per
app or machine, each with a name of your own choosing (`laptop`, `home-server`).
The full key is shown **once**, at creation — the relay stores only its SHA-256
hash, so a lost key is minted anew, never recovered. The same keys authenticate
the [chat page](chat.md) and the [Agent API](dashboard.md#agent-api), and they
are what the usage pages group by.

## Revoking

**Revoke** on a live key ends it immediately: the relay refuses it on the next
request (a key revoked mid-session is refused, streaming included), and the row
stays in the list marked *revoked* with the moment it was retired. Revoking is
the normal end of a key's life and it is reversible in one direction only —
there is no un-revoke, only a new key.

## The list stays readable

Revoked keys sort **below** the live ones (each group keeps creation order), and
they are **hidden by default**: the list is your working set, so a key you
retired last year does not push the live ones down. Nothing disappears silently
— the panel carries a **Show revoked (N)** control whenever any revoked key
exists, and an account whose keys are all revoked says so instead of showing an
empty table.

## Deleting a key for good

A revoked key that **never served** can be removed with **Delete** (confirm).
This removes the key row itself; the usage history is untouched.

A key that **has served** has no Delete button. In its place the row says
**kept for usage history**, and the API answers a delete attempt with
`409 key has usage history — it can be revoked, not deleted`. That is
deliberate: usage rows point at a key by id and resolve its name from that row,
so deleting a key that served would blank its name in every past request — the
`(deleted key)` shape the History page would otherwise show you instead of a
key you once had. Keeping the row is also what lets you still filter History by
a key you no longer use.

Two consequences worth knowing:

- **Delete only appears on revoked keys** — revoke first, then the row becomes
  removable if it never served.
- **The verdict follows the usage log, not the key.** Usage rows older than the
  [retention window](retention.md) are gone, so a long-retired key can become
  deletable once its history has aged out, even though it was used.
