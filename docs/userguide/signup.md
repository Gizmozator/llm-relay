# Invite-only signup

Registration is closed by default — there is no open signup. An admin mints
a **one-time invite code** in the **Invites** drawer of the **Users** page —
the button sits in the page head beside the title (the old `/admin/invites`
link redirects to the Users page and opens the drawer;
optionally labelled and
with an expiry), and hands it over out of band. The friend opens the
dashboard, switches the login card to **Sign up**, and enters username +
password + code: they get a normal user account (standard defaults,
`role=user`, default multiplier) and land straight in. Each code works
exactly once; unused codes can be revoked, and a lost code is simply
revoked and re-minted — codes are shown once and only their SHA-256 hash
is stored. Signup rides the same per-IP rate limiter as login, so code
guessing costs the same budget as password guessing. The
`ADMIN_USERNAME`/`ADMIN_PASSWORD` bootstrap is untouched by all this: it
still only applies on the very first run against an empty database.

## Renaming an account

Anyone can rename their own username in the **Account** dialog (the avatar
menu): type the new name and save — the same rules as signup apply (no
whitespace-only names, at most 64 bytes, reserved names refused: the audit
actors `system` and `user#<n>`, and the names the Usage pages use for
federation identities — `federation`, `Federation`, `Federation - <hub>`,
`Peer: <partner>`, `(deleted user)` — so an account can never impersonate one
of those rows), and a name someone else already holds is refused with "username
taken". An admin can rename **any** account from the **Users** page (edit
the username cell in the row).

A rename is safe by design: API keys, sessions and usage history all follow
the account id, so nothing you had keeps working any less — and signing in
uses the new name immediately (the old one stops working). The **original**
name is kept for admins: the Users page shows "formerly known as X" under a
renamed account (your own view never shows it). Every rename lands in the
audit trail with actor and `old → new`.
