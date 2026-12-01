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
