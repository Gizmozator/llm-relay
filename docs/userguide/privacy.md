# Privacy and trust

## What the relay records

The relay meters requests; it does not read them. Per request it stores a
`usage_log` row: timestamp, user, API key id, endpoint, model (requested and
upstream), session id, client IP, HTTP status, latency, token counts
(input / output / cached / cache-write) and cost. The **History** page is
exactly that table — no request bodies, no messages, no completions.

Also stored:

- **Audit log** — admin actions (who changed what, when, with a username snapshot).
- **Server logs** — a one-line summary of every non-200 request (user, key,
  model, IP, duration, token counts) and stream diagnostics (timings, byte
  counts — never payload).
- **Session ids** — your `X-Session-Id` header, stored only as a one-way
  `h:<sha256>` digest (#226 — the raw string never lands in the database),
  or a one-way hash derived from the conversation when the client sends
  none; used for grouping and group-routing affinity, not content recovery.

Secrets: `sk-` API keys and invite codes are stored only as SHA-256 hashes and
shown once; passwords are bcrypt hashes. Upstream backend keys are stored in
the database like other operator secrets (file permissions are the boundary).

## Outbound calls the relay makes itself

Beyond the upstreams and federation peers *you* configure, the relay makes one
routine third-party call: the **update check** — an anonymous `GET` to GitHub's
public releases endpoint about every 12 h to see whether a newer release exists
([deployment.md](deployment.md)). It carries **no instance data** (a generic
`User-Agent`, no version, no identifiers), the answer is held in memory only,
and it is fully off with `UPDATE_CHECK=0` or on any dev build.

## The trust model

The official build never stores conversation content — but a relay is a
**proxy**, and a proxy can see everything that flows through it. The source is
open, and modifying it is easy (more so every year); so when you use someone
else's hub, or connect your spoke to a federation, you are trusting *their
deployment*, not just this repository:

- On **your** relay you control the binary — build it from source if you want
  the guarantee rather than the promise.
- Traffic your apps send **through another relay** (a friend's hub, a federated
  model) passes through their proxy in whatever form the upstream transport
  gives it; the operator could log or read it if they chose to. Metering
  metadata (who used which model, how many tokens, from where) is inherently
  visible to the operator of the relay that serves you.
- A spoke dialing into a hub shares its models' traffic with that hub the same
  way; usernames stay local, the hub stamps its own identity on forwarded
  traffic.
- Since #151 the hub also tells the spoke **which of its own accounts the
  spoke's `fed-` token belongs to** (the username behind the token, echoed once
  in the connect handshake). That is the account of whoever minted the token and
  handed it over — so a token you give someone else discloses your username on
  this hub to them, which the token itself already implied. The spoke keeps it
  per connection for one purpose: recognising your own traffic so it is not
  double-booked in its fairness ledger. It is never sent back to the hub and
  never shown on any page or API.

Short version: the software doesn't snoop, the operator could — pick your
federations like you pick your sysadmins.

## Why not end-to-end encryption?

Because the endpoint has to hold the plaintext: inference needs the raw
prompt, so whoever serves the model — the whole point of federation — can
always see it. Encryption could only protect the hops *before* the one that
runs the model. And it would need every client to cooperate: content
encryption means the app encrypts toward the serving box's key, and no
OpenAI-compatible client does custom framing — you would protect your own
tooling only, while breaking the "any client just works" property that makes
the relay useful.

What the relay does instead:

- **Every machine-to-machine link is TLS-only** — spoke→hub and
  connector→relay refuse cleartext handshakes, and self-signed certs are
  pinned by fingerprint so an on-path attacker cannot impersonate a hub
  ([tls.md](tls.md)). Client→relay is HTTPS behind your reverse proxy.
- **Nothing but metadata is stored** — an operator can read traffic that
  passes through, but there is no content archive to steal.
- **Sharing controls decide who can ever be the endpoint** — `local`
  visibility, `owner only` / allowlist sharing, and spokes pooling only their
  own machines mean you choose which operators can serve your traffic.

The only real answer to a compromised serving box is hardware: attested
trusted execution environments (remote attestation proving which binary runs
before a client sends a prompt). That is an enterprise rabbit hole far outside
this relay's scope — so the honest posture is: *collect nothing you don't
need, encrypt everything in transit, and let the sharing controls pick the
operators you trust.*
