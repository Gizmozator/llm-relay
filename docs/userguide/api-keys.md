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

Both tables are live: they re-read every 10 s while the tab is in the
foreground (#188), so **Last used** flips off *never* the moment an app takes
the key you just pasted, and a server token's **Last seen** follows its
spoke. A tab you left in the background does not poll at all and catches up
the instant you come back to it.

A reload that fails does not take the list with it. Once the keys have loaded
once, a later failed load keeps the rows on screen under a **Refresh failed —
showing the last loaded keys** note with a **Retry** button, so a network blip
never hides your key names or prefixes or leaves you unable to revoke; the same
holds for the server-token table. The note sits above the list rather than
inside it, so it also appears over the **No active keys — all N of your keys are
revoked** view: a poll that fails while every key is revoked says so instead of
leaving that count standing on its own (#188). Only a first load that fails —
when there is nothing to show yet — replaces the table with the error.

## Deleting a key for good

**Delete** removes the key row itself, and it is offered only on a key that is
**already revoked** and has **not recorded any usage**. A key that has already
recorded usage cannot be deleted: its row is what lets you still **filter**
History by that key. So a served key has no Delete button; its row says
**kept for usage history** and the API answers a delete attempt with
`409 key has usage history — it can be revoked, not deleted`.

The *names* in your history no longer depend on that row: every usage row keeps
its own copy of the key's name from the moment it was recorded, so a key that
disappears entirely — deleted here, or removed along with its account — still
shows under the name it had, never `(deleted key)`. What you lose with the row is
the filter, not the name.

The server enforces the same order the page does: a **live** key is refused too,
with `409 key is still active — revoke it first, then delete it`.

**One window the delete cannot close.** Usage is recorded *after* a response ends,
so a request still in flight when you delete can record its row afterwards. That
row still names the key it was metered under, but nothing can filter it by that
key any more (the filter needs the key row). Revoking first is what keeps that
window small (nothing new authenticates against a revoked key), but a stream
already running at revoke time can still land its row after the delete.

One more consequence worth knowing:

- **The verdict follows the usage log, not the key.** Usage rows older than the
  [retention window](retention.md) are gone, so a long-retired key can become
  deletable once its history has aged out, even though it was used.
