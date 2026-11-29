# Login sessions and remember-me

A dashboard login mints a JWT valid for **12 h** by default. The login form
carries a **Remember me on this device** checkbox (default OFF): checked, the
token gets the long `JWT_TTL_REMEMBER` lifetime instead (default **8760h** —
one year), so a personal machine stays signed in between visits. Signup and
invite redemption always use the default TTL.

A long-lived token is only safe if it can be revoked before its expiry, so
every user carries a **token epoch** (`users.tokens_valid_after`): any JWT
issued before that instant is rejected at the middleware, whatever its `exp`
says. The epoch is bumped — killing every dashboard session the account has
— whenever the **password changes** (self-service or admin reset), the
**role changes**, or an admin presses **Sign out** on the Users page
(force-logout; the account itself and its `sk-` API keys are untouched, only
dashboard sessions die). A token whose role claim no longer matches the live
row is rejected too, so a session can never act on a stale role. The epoch
arrives with migration 0032, which stamps every existing account at migration
time: **upgrading logs out every existing dashboard session once** — all users
sign in again on their next request.

**Residual exposure, honestly:** a stolen remember-me token is a bearer
credential that survives on the stolen device **until the next epoch bump or
its expiry** — up to a year if nobody notices. There is no per-session
registry to revoke one browser out of many; revocation is per-account and
all-or-nothing. If a laptop is lost, sign in as an admin and press **Sign
out** on that user (or change their password): every session they hold dies
at its next request. The bump granularity is one second (JWT `iat`
precision): a token minted in the same second as the bump survives it. The
checkbox is deliberately OFF by default and belongs on personal machines
only — never a shared or borrowed one.
