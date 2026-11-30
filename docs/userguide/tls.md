# TLS for machine channels

Both machine-to-machine channels — spoke→hub federation connect and
connector→relay remote-backend connect — run over **TLS only**. There is no
cleartext opt-out: the connect endpoints answer `403 TLS required` to any
request that did not arrive over TLS. Two deployment shapes are supported:

- **Self-signed (the relay holds its own cert).** On the admin **Settings**
  page, the **TLS certificate** panel mints an ECDSA self-signed cert for the
  host names peers dial, and shows its **fingerprint** (`sha256:…`). The relay
  serves the relay mux over TLS on `TLS_PORT` (default `8443`) with that cert.
  Each peer pins the fingerprint: a spoke pastes it into the Federation page's
  **Hub pin** field; a connector sets `RELAY_PIN` in its `.env`. Regenerating
  replaces the key pair (every peer must re-pin); deleting stops all handshakes
  until a new cert exists. The host-name box is prefilled with the certificate's
  current SANs — and after a delete it keeps the set that was just there — so a
  rotation edits the old list instead of retyping every name from memory; edit
  it freely before re-issuing to add or drop a name.
- **TLS-terminating reverse proxy (the reference shape).** The proxy holds a
  real CA cert and forwards to the relay over plain HTTP. Then set
  `TLS_PORT=0` (no TLS listener) and **`TRUST_PROXY_HEADERS=true`** — with
  `TLS_PORT=0`, `X-Forwarded-Proto: https` from the proxy satisfies the gate.
  Peers dial the proxy's `https://` URL and verify normally against the system
  CA store: no pin, no generated cert. **Without `TRUST_PROXY_HEADERS` a
  proxied relay refuses its own spokes and connectors with 403** — set it.
  (`X-Forwarded-Proto` is honoured *only* with `TLS_PORT=0`: a relay that binds
  its own TLS listener has no proxy in front of the machine channels, so a
  forged header on the plain port must not bypass the gate — peers there dial
  the `wss` listener instead.)

The plain relay port (`PORT`) is untouched and keeps serving `/v1/*` over
whatever it always did; only the two connect endpoints are gated. The cert
lives in the database (single row), its private key plaintext-at-rest like every
other secret there — the file's permissions are the boundary.
