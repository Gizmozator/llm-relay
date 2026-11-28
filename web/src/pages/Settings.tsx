import { useState } from 'react';
import type { FormEvent } from 'react';
import { api, errMsg } from '../api';
import type { TlsView } from '../api';
import { useLoad } from '../useLoad';
import { retentionOptions } from '../retention';
import { apiBaseUrl } from '../relayurl';
import { buildSettingsPut } from '../settingsPut';
import { useUserBackends } from '../userbackends';
import { useToast } from '../components/Toast';
import { Banner, CheckboxField, ConfirmButton, CopyField, Field, Loading } from '../components/ui';

/**
 * One helper for every "the write landed but the re-read failed" path
 * (#41 ocr round): the console keeps the real error (401 vs timeout vs
 * 500) for diagnosis, the toast stays one shared sentence that cannot
 * drift across its three call sites.
 */
function staleRefresh(toast: ReturnType<typeof useToast>, what: string, err: unknown): void {
  console.error(`${what} refresh failed:`, err);
  toast.push('error', `${what}, but the view could not refresh — the values shown may be stale.`);
}

export default function SettingsPage() {
  const toast = useToast();
  const settings = useLoad(() => api.settings(), []);
  const info = useLoad(() => api.info(), []);
  // The sidebar's "My servers" entry gates on this shared flag; a save here
  // pushes the echoed value into it so the nav reacts without a reload.
  const ubFlags = useUserBackends();
  const [currency, setCurrency] = useState<string | null>(null);
  const [retention, setRetention] = useState<number | null>(null);
  const [versionWarn, setVersionWarn] = useState<boolean | null>(null);
  // Self-service backends (ticket #35): same "null = untouched" discipline
  // as version_warn — the PUT only carries what the admin actually moved.
  const [userBackends, setUserBackends] = useState<boolean | null>(null);
  const [ubAllowPrivate, setUbAllowPrivate] = useState<boolean | null>(null);
  const [busy, setBusy] = useState(false);

  const current = currency ?? settings.data?.currency ?? '';
  const currentRetention = retention ?? settings.data?.retention_days ?? 0;
  const currentVersionWarn = versionWarn ?? settings.data?.version_warn ?? true;
  const currentUserBackends = userBackends ?? settings.data?.user_backends ?? false;
  const currentUbAllowPrivate = ubAllowPrivate ?? settings.data?.user_backends_allow_private ?? false;
  // allow_private is meaningless while the master toggle is off — the checkbox
  // is disabled and shown off, and its edit never counts as dirty (a save
  // that turns the master off additionally disarms the flag in the same PUT,
  // so the relaxation cannot outlive the feature — see settingsPut.ts).
  const dirty =
    (currency !== null && currency !== (settings.data?.currency ?? '')) ||
    (retention !== null && retention !== (settings.data?.retention_days ?? 0)) ||
    (versionWarn !== null && versionWarn !== (settings.data?.version_warn ?? true)) ||
    (userBackends !== null && userBackends !== (settings.data?.user_backends ?? false)) ||
    (currentUserBackends &&
      ubAllowPrivate !== null &&
      ubAllowPrivate !== (settings.data?.user_backends_allow_private ?? false));

  const save = async (e: FormEvent) => {
    e.preventDefault();
    if (!settings.data) return;
    const code = current.trim().toUpperCase();
    // The server accepts ^[A-Za-z]{2,5}$ (admin.go currencyRe). Forcing
    // exactly 3 here made a stored 2/4/5-letter code (settable through the
    // API) block every unrelated save on this page, with a toast naming a
    // box the admin never touched (scan2 #69).
    if (!/^[A-Z]{2,5}$/.test(code)) {
      toast.push('error', 'Currency must be a 2–5 letter ISO code, e.g. EUR.');
      return;
    }
    setBusy(true);
    try {
      // Only what the admin actually moved rides the PUT (buildSettingsPut):
      // always sending all five values could silently revert a second admin's
      // concurrent change with this page's stale copy.
      const echo = await api.putSettings(
        buildSettingsPut(settings.data, {
          currency: code,
          retentionDays: retention ?? undefined,
          versionWarn: versionWarn ?? undefined,
          userBackends: userBackends ?? undefined,
          userBackendsAllowPrivate: ubAllowPrivate ?? undefined,
        }),
      );
      // The nav's "My servers" entry follows the echoed truth immediately.
      ubFlags.saved(echo.user_backends);
      toast.push('success', 'Settings saved.');
      setCurrency(null);
      setRetention(null);
      setVersionWarn(null);
      setUserBackends(null);
      setUbAllowPrivate(null);
      // Await the refresh (#41, the #6 pattern): the PUT landed, so the
      // success toast is true — but if the re-read fails the form keeps
      // showing the last loaded values under an inline banner (below), so
      // say so instead of pretending the view is current.
      try {
        await settings.reloadAsync();
      } catch (err: unknown) {
        staleRefresh(toast, 'Saved', err);
      }
    } catch (err: unknown) {
      toast.push('error', errMsg(err));
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="page">
      <div className="page-head">
        <h2>Settings</h2>
      </div>

      {settings.loading && !settings.data ? (
        <Loading />
      ) : !settings.data ? (
        <Banner>{settings.error ?? 'Could not load settings.'}</Banner>
      ) : (
        <>
          {/* A failed re-read must not swap the form for a bare banner
              (#41 ocr round): keep the last loaded values with an inline
              warning + retry, the Backends pattern. */}
          {settings.error && (
            <Banner>
              Refresh failed — showing the last loaded settings: {settings.error}{' '}
              <button className="btn small" onClick={() => settings.reload()}>
                Retry
              </button>
            </Banner>
          )}
          <form className="panel form-stack settings-form" onSubmit={save}>
            <Field label="Currency code (ISO 4217, shown with every cost)">
              <input
                className="input"
                maxLength={5}
                value={current}
                onChange={(e) => setCurrency(e.target.value.toUpperCase())}
              />
            </Field>
            <Field label="Usage data retention">
              <select
                className="input"
                value={currentRetention}
                onChange={(e) => setRetention(Number(e.target.value))}
              >
                {/* The server may hold a window outside the presets (the API
                    accepts any 30..3650); retentionOptions keeps it visible
                    instead of rendering the select blank. */}
                {retentionOptions(currentRetention).map((o) => (
                  <option key={o.value} value={o.value}>
                    {o.label}
                  </option>
                ))}
              </select>
            </Field>
            <p className="dim">
              Usage rows older than the retention window are deleted once a day (and
              right after you lower it here). Keep forever never deletes anything; the
              database file keeps the space freed by purged rows for reuse.
            </p>
            {/* CheckboxField, not Field: Field renders a <label>, and a
                checkbox-line <label> nested inside it is invalid HTML with
                double activation — clicking the caption toggles twice
                (ticket #41). */}
            <CheckboxField label="Warn when this relay is out of date">
              <label className="checkbox-line">
                <input
                  type="checkbox"
                  checked={currentVersionWarn}
                  onChange={(e) => setVersionWarn(e.target.checked)}
                />
                <span>
                  Show a red banner to all users when a connected server runs a newer
                  version than this relay
                </span>
              </label>
            </CheckboxField>
            <CheckboxField label="Let users register their own servers">
              <label className="checkbox-line">
                <input
                  type="checkbox"
                  checked={currentUserBackends}
                  onChange={(e) => setUserBackends(e.target.checked)}
                />
                <span>
                  Users get a “My servers” page to register and sync their own
                  backends (owned by them, credited in the fairness ledger).
                  Meant for spoke / standalone boxes — on a hub keep this off:
                  user capacity arrives through federation instead.
                </span>
              </label>
            </CheckboxField>
            <CheckboxField label="Allow private targets for user servers">
              <label className="checkbox-line">
                <input
                  type="checkbox"
                  // Gated on the master toggle: while user registration is off
                  // this flag means nothing, and letting it be armed early
                  // would pre-disable the SSRF guard for the moment someone
                  // enables the feature. Disabled + visually off; a save that
                  // turns the master off disarms it too (see settingsPut.ts).
                  checked={currentUserBackends && currentUbAllowPrivate}
                  disabled={!currentUserBackends}
                  title={
                    currentUserBackends
                      ? undefined
                      : 'Turn on user server registration first — while that is off this flag is kept off'
                  }
                  onChange={(e) => setUbAllowPrivate(e.target.checked)}
                />
                <span>
                  By default user-supplied server URLs may not point at link-local
                  or cloud-metadata addresses (169.254.0.0/16, fe80::/10 — cheap
                  SSRF defence; private LAN ranges and localhost are always
                  allowed). Check this to drop that block entirely. Only
                  meaningful while user registration is on.
                </span>
              </label>
            </CheckboxField>
            <div>
              <button className="btn primary" type="submit" disabled={busy || !dirty}>
                {busy ? 'Saving…' : 'Save'}
              </button>
            </div>
          </form>

          <section className="panel">
            <h3>Public URLs</h3>
            {info.loading && !info.data ? (
              <Loading />
            ) : info.error ? (
              <Banner>{info.error}</Banner>
            ) : (
              <div className="form-stack">
                <CopyField
                  label="Relay URL (what users put in their apps)"
                  value={apiBaseUrl(info.data?.relay_url)}
                  hint="Not configured by the admin (PUBLIC_RELAY_URL)."
                />
                <CopyField
                  label="Dashboard URL"
                  value={info.data?.dashboard_url ?? ''}
                  hint="Not configured by the admin (PUBLIC_DASHBOARD_URL)."
                />
              </div>
            )}
          </section>
        </>
      )}

      <TlsPanel />
    </div>
  );
}

/**
 * Instance TLS certificate (plan 2026-11-24-remote-tls-v1). The relay serves
 * its machine channels (federation + remote-backend connect) over TLS with
 * this cert; peers pin its fingerprint. A relay behind a TLS-terminating
 * reverse proxy with a real cert needs none of this — the note says so.
 */
function TlsPanel() {
  const toast = useToast();
  const tls = useLoad(() => api.tls(), []);
  const [hosts, setHosts] = useState('');
  const [busy, setBusy] = useState(false);
  const [certPem, setCertPem] = useState('');

  const generate = async (regenerate: boolean, fallbackHosts: string[] = []) => {
    const list = hosts
      .split(/[\n,]/)
      .map((h) => h.trim())
      .filter(Boolean);
    // The configured view shows the SANs read-only, so there is nothing to
    // type there: Regenerate re-issues for the names the certificate already
    // has (#50 ocr — without this the two-step arm could only ever produce an
    // "enter a host name" toast, i.e. a guard on an action that cannot run).
    const names = list.length > 0 ? list : fallbackHosts.filter(Boolean);
    if (names.length === 0) {
      toast.push('error', 'Enter at least one host name or IP.');
      return;
    }
    setBusy(true);
    try {
      const res = await api.tlsGenerate(names);
      toast.push(
        'success',
        regenerate ? 'Certificate regenerated.' : 'Certificate generated.',
      );
      setCertPem(res.cert_pem);
      setHosts('');
      // Await the refresh (#41, the #6 pattern): a failed re-read would
      // leave the OLD fingerprint on screen beside the success toast —
      // exactly the value peers pin, so staleness must be loud.
      try {
        await tls.reloadAsync();
      } catch (err: unknown) {
        staleRefresh(toast, 'Generated', err);
      }
    } catch (err: unknown) {
      toast.push('error', errMsg(err));
    } finally {
      setBusy(false);
    }
  };

  const remove = async () => {
    setBusy(true);
    try {
      await api.tlsDelete();
      toast.push('success', 'Certificate deleted.');
      setCertPem('');
      try {
        await tls.reloadAsync();
      } catch (err: unknown) {
        staleRefresh(toast, 'Deleted', err);
      }
    } catch (err: unknown) {
      toast.push('error', errMsg(err));
    } finally {
      setBusy(false);
    }
  };

  if (tls.loading && !tls.data) return <Loading />;

  const view: TlsView | null = tls.data;
  const configured = !!view?.configured;

  return (
    <section className="panel">
      <h3>TLS certificate</h3>
      <p className="dim">
        Machine channels (federation and remote backends) connect over TLS only. Generate a
        self-signed certificate here and give peers its fingerprint to pin, or leave this
        empty if a TLS-terminating reverse proxy already serves this relay with a real
        certificate (set <code className="mono">TRUST_PROXY_HEADERS=true</code> in that
        case).
      </p>

      {tls.error ? <Banner>{tls.error}</Banner> : null}

      {configured && view ? (
        <div className="form-stack">
          <CopyField
            label="Fingerprint (peers paste this as hub_pin / RELAY_PIN)"
            value={view.fingerprint ?? ''}
            hint="No fingerprint."
          />
          <div className="field">
            <span className="field-label">Host names (SANs)</span>
            <span>{(view.sans ?? []).join(', ') || '—'}</span>
          </div>
          <div className="field">
            <span className="field-label">Expires</span>
            <span>{view.not_after ?? '—'}</span>
          </div>
          <div className="field">
            <span className="field-label">Created</span>
            <span>{view.created_at ?? '—'}</span>
          </div>
          {certPem ? (
            <CopyField
              label="Certificate PEM (one-time — for an optional proxy install)"
              value={certPem}
              hint=""
            />
          ) : null}
          <div className="copy-row">
            {/* Regenerate invalidates every peer's pin, so it gets the same
                two-step arm the Delete beside it has — a single misclick
                used to break every federation connection at once (#50). */}
            <ConfirmButton
              label={busy ? 'Working…' : 'Regenerate'}
              className="btn"
              disabled={busy}
              title="Re-issues the certificate for its current host names; mints a new key pair, so every peer must re-pin the new fingerprint."
              onConfirm={() => generate(true, view.sans ?? [])}
            />
            <ConfirmButton label="Delete" onConfirm={remove} disabled={busy} />
          </div>
          <p className="dim">
            Regenerating replaces the key pair: existing connections are unaffected, but
            every peer must update its pin before it can reconnect. Deleting stops all
            TLS handshakes until a new certificate is generated.
          </p>
        </div>
      ) : (
        <div className="form-stack">
          <Field label="Host names / IPs (one per line — the names peers dial)">
            <textarea
              className="input mono"
              rows={3}
              placeholder={'relay.example.fi\n192.0.2.10'}
              value={hosts}
              onChange={(e) => setHosts(e.target.value)}
            />
          </Field>
          <div>
            <button className="btn primary" type="button" disabled={busy} onClick={() => generate(false)}>
              {busy ? 'Generating…' : 'Generate certificate'}
            </button>
          </div>
        </div>
      )}
    </section>
  );
}
