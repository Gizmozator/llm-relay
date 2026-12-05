import { Link } from 'react-router-dom';
import { ROUTES } from '../routes';
import { api } from '../api';
import { relayBase } from '../relayurl';
import { useAuth } from '../auth';
import { useLoad } from '../useLoad';
import { Banner, CodeBlock, CopyField, Loading } from '../components/ui';
// Canonical connector templates: the dashboard shows (and lets you copy) the
// very files that ship in deploy/remote-backend/, imported at build time so
// the page can never drift from them — edit the file, rebuild the web, it
// updates.
import composeRaw from '../../../deploy/remote-backend/docker-compose.yml?raw';
import connectorEnvRaw from '../../../deploy/remote-backend/.env.example?raw';
// The full-server pair (dashboard + admin), same build-time import, for a
// machine that has no relay yet and wants the whole thing rather than a
// bare connector.
import fullComposeRaw from '../../../deploy/full-server/docker-compose.yml?raw';
import fullEnvRaw from '../../../deploy/full-server/.env.example?raw';

/**
 * Setup guide ("set up your home server"): how a user enrolls their own
 * relay as a spoke of this hub. Hub-only surface — rendered only while this
 * instance is a hub (the AgentGuide gating pattern, via GET /api/federation/role).
 */
export default function SetupGuidePage() {
  const { user } = useAuth();
  // Both feeds are one-shot (#50 verdict on stale): nothing on this page ever
  // calls reload, so `stale` cannot fire and there is nothing to surface — the
  // failed-load paths are the explicit role banner below and the info hints.
  const role = useLoad(() => api.fedRole(), []);
  const info = useLoad(() => api.info(), []);
  // The spoke dials {hub_url}/federation/v1/connect, so what goes into its
  // config is this relay's base URL — no path.
  const hubUrl = relayBase(info.data?.relay_url);
  const hubPin = info.data?.tls_fingerprint ?? '';
  // The shipped .env.example carries a placeholder relay; when this hub
  // advertises its own URL (PUBLIC_RELAY_URL), fill it into the copyable env
  // so the file works as-is. A self-signed hub also fills RELAY_PIN: the page
  // shows the pin right above, and a generated .env that left it commented
  // would fail the very TLS check the guide just told the user to pin to (#50).
  // Everything else is copied verbatim from the repo file.
  let connectorEnv = connectorEnvRaw;
  if (hubUrl) connectorEnv = connectorEnv.replace(/^RELAY_URL=.*$/m, () => `RELAY_URL=${hubUrl}`);
  // `#?[ \t]*`, not `\s*`: with the m flag \s also eats newlines, so a bare
  // "#" line above RELAY_PIN would be swallowed together with its line break.
  if (hubPin) connectorEnv = connectorEnv.replace(/^#?[ \t]*RELAY_PIN=.*$/m, () => `RELAY_PIN=${hubPin}`);

  if (role.loading && !role.data) return <Loading />;
  // Same page wrapper as the sibling branches (#141) — a bare Banner would
  // render unstyled and flush to the layout instead of as a page.
  if (role.error)
    return (
      <div className="page">
        <div className="page-head">
          <h2>Connect your server</h2>
        </div>
        <Banner>Could not load federation role: {role.error}</Banner>
      </div>
    );
  if (role.data?.role !== 'hub') {
    return (
      <div className="page">
        <div className="page-head">
          <h2>Connect your server</h2>
        </div>
        <Banner kind="info">
          This relay is not a federation hub right now, so there is nothing to
          connect to.{' '}
          {user?.role === 'admin' ? (
            <>
              An admin can enable the hub role on the{' '}
              <Link to={ROUTES.adminFederation}>Federation</Link> page.
            </>
          ) : (
            'An admin can enable the hub role in the admin Federation settings.'
          )}
        </Banner>
      </div>
    );
  }

  return (
    <div className="page">
      <div className="page-head">
        <h2>Connect your server</h2>
        <span className="dim">share your machine’s models with the group</span>
      </div>

      <section className="panel">
        <h3>What this does</h3>
        <p className="dim">
          Your relay joins this hub as a <b>spoke</b>: it keeps running on its
          own, and the models you opt in become visible (and usable) for the
          group through the hub. Your spoke dials the hub out over one
          encrypted channel — the hub never needs to reach into your network.
        </p>
      </section>

      <section className="panel">
        <h3>1. Create your server token</h3>
        <p className="dim">
          On <b>this</b> dashboard, open <Link to={ROUTES.keys}>My keys</Link> and
          create a credential of type <b>Server token</b>, named after your
          machine. The <code className="mono">fed-…</code> token is shown once —
          copy it now.
        </p>
      </section>

      <section className="panel">
        <h3>2. Point your relay at this hub</h3>
        <p className="dim">
          On <b>your own</b> relay’s dashboard, open{' '}
          <code className="mono">Admin → Federation</code>, set the role to{' '}
          <b>spoke</b>, and fill in:
        </p>
        <div className="form-stack">
          {/* Gate on the load: while info is in flight (or failed) hubUrl is
              empty, and the CopyField hint would falsely claim the hub
              admin left PUBLIC_RELAY_URL unset. */}
          {info.loading && !info.data ? (
            <Loading label="Loading hub URL…" />
          ) : info.error ? (
            <Banner>Could not load this relay’s URL: {info.error}</Banner>
          ) : (
            <CopyField
              label="Hub URL"
              value={hubUrl}
              hint="Not configured by the hub admin (PUBLIC_RELAY_URL) — ask the admin for the hub’s base URL."
            />
          )}
          {/* The connector refuses a non-HTTPS relay outright (config: RELAY_URL
              must be https://), so any other scheme — or none — is a dead end the
              guide must name instead of letting the user paste it in and fail
              later (#50). relay_url is advertised verbatim and unvalidated. */}
          {hubUrl && !hubUrl.startsWith('https://') && (
            <Banner>
              This hub advertises a URL that is not <code className="mono">https://</code>.
              Federation requires TLS — a spoke will not connect to it (and the token would
              cross the wire unencrypted). The hub admin must set{' '}
              <code className="mono">PUBLIC_RELAY_URL</code> to the{' '}
              <code className="mono">https://</code> address.
            </Banner>
          )}
          {hubPin ? (
            // hint="" — CopyField only renders a hint when value is empty,
            // and this branch only renders when the pin exists: the old hint
            // was unreachable and wrong for this field anyway (#141).
            <CopyField
              label="Hub pin (this hub uses a self-signed cert — paste as hub_pin)"
              value={hubPin}
              hint=""
            />
          ) : null}
        </div>
        <p className="dim">
          and paste your <code className="mono">fed-…</code> token
          {hubPin ? ' and the hub pin above' : ''}
          . Save — the channel comes up within seconds; the page shows its live status.
        </p>
      </section>

      <section className="panel">
        <h3>3. Choose what to share</h3>
        <p className="dim">
          Nothing is shared until you opt in: on your relay’s{' '}
          <code className="mono">Admin → Models</code> page set each model’s{' '}
          <b>Share</b> to <code className="mono">all</code>. Paid or private
          models simply stay <code className="mono">local</code> and never
          appear on the hub. (The <code className="mono">allowlist</code> and{' '}
          <code className="mono">owner only</code> choices share with selected
          relays only — on a spoke they are effectively local: only{' '}
          <code className="mono">all</code> is pushed to the hub.)
        </p>
      </section>

      <section className="panel">
        <h3>No relay on that machine yet?</h3>
        <h4>Option A — full relay server</h4>
        <p className="dim">
          Steps 1–3 assume the machine already runs its own relay. If it does
          not and you want the full server — a dashboard, several models, your
          own users and keys — start it with these two files. Fill in{' '}
          <code className="mono">.env</code>, run{' '}
          <code className="mono">docker compose up -d</code>, open the dashboard
          on port 8081, then come back to steps 2–3 above to point it at this
          hub.
        </p>
        <CodeBlock title="docker-compose.yml" text={fullComposeRaw} />
        <CodeBlock title=".env" text={fullEnvRaw} />
        <h4>Option B — bare engine box (remote backend, no dashboard)</h4>
        <p className="dim">
          If that machine runs just one engine and you only want to expose it to{' '}
          <b>this</b> relay: have an admin create a{' '}
          <b>remote backend</b> on the <Link to={ROUTES.adminBackends}>Backends</Link>{' '}
          page — the <code className="mono">rb-…</code> connect token is shown
          once. Put these two files next to each other, fill in the engine and
          that token, then <code className="mono">docker compose up -d</code>.
          The box dials in over one outbound channel (no inbound ports), shows up
          as a backend here, and its models arrive via <b>Sync models</b>.
        </p>
        <p className="dim">
          The connector is the same <code className="mono">llm-relay</code>{' '}
          binary in connector mode (<code className="mono">HEADLESS=true</code>):
          it owns no state and serves no dashboard — everything it exposes
          belongs to its relay. By default it binds no ports at all; to let this
          box also act as its LAN’s gateway to the relay, uncomment{' '}
          <code className="mono">PROXY_LISTEN=8080</code> in the{' '}
          <code className="mono">.env</code> below — the connector then serves
          a local <code className="mono">/v1</code> listener and forwards
          clients over the channel (the relay authenticates each client’s{' '}
          <code className="mono">sk-</code> key itself — no keys live on the
          box). It is <b>not</b> a relay itself and cannot join the federation
          as a spoke; for that, use option A.
        </p>
        <CodeBlock title="docker-compose.yml" text={composeRaw} />
        <CodeBlock title=".env" text={connectorEnv} />
        {/* Gated on a COMPLETED info load (#41): while it is still in
            flight, or after it failed, an empty hubUrl says nothing about
            PUBLIC_RELAY_URL — blaming the hub admin would be a wrong
            diagnosis. Only a successful load with no URL proves it unset. */}
        {/* Failed load: the .env above still carries the placeholder host and
            the only other signal is far up in step 2 — say it here too (#141). */}
        {info.error && (
          <p className="dim">
            Could not read this relay’s URL ({info.error}), so{' '}
            <code className="mono">RELAY_URL</code> above is still the example host —
            replace it with this relay’s URL before starting.
          </p>
        )}
        {info.data && !hubUrl && (
          <p className="dim">
            The hub admin has not set <code className="mono">PUBLIC_RELAY_URL</code>,
            so <code className="mono">RELAY_URL</code> above is still the example
            host — replace it with this relay’s URL before starting.
          </p>
        )}
      </section>

      <section className="panel">
        <h3>Good to know</h3>
        <p className="dim">
          Usage through your models is metered to the hub user who asked, and
          credited to your account as served capacity — the hub’s Federation
          page keeps the fairness ledger. If your spoke goes offline, its models
          vanish from the hub until it reconnects; the token can be rotated (or
          revoked) at any time from My keys.
        </p>
      </section>
    </div>
  );
}
