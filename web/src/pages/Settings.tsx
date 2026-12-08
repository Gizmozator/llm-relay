import { useState } from 'react';
import type { FormEvent, ReactNode } from 'react';
import { api, errMsg } from '../api';
import type { TlsView } from '../api';
import { useLoad } from '../useLoad';
import type { LoadState } from '../useLoad';
import { retentionOptions } from '../retention';
import { apiBaseUrl } from '../relayurl';
import { buildSettingsPut } from '../settingsPut';
import { seedHosts, sansText } from '../tlsSans';
import { useUserBackends } from '../userbackends';
import { useToast, staleRefresh } from '../components/Toast';
import { Banner, CheckboxField, ConfirmButton, CopyField, Field, Loading } from '../components/ui';
import { confirmKey } from '../components/confirm';

export default function SettingsPage() {
  const toast = useToast();
  const settings = useLoad(() => api.settings(), []);
  const info = useLoad(() => api.info(), []);
  // The sidebar's "My backends" entry gates on this shared flag; a save here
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
      // The nav's "My backends" entry follows the echoed truth immediately.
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

      <LoadGate load={settings} errorText="Could not load settings.">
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
        <form className="panel form-stack settings-form settings-form-wide" onSubmit={save}>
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
          <CheckboxField label="Let users register their own backends">
            <label className="checkbox-line">
              <input
                type="checkbox"
                checked={currentUserBackends}
                onChange={(e) => setUserBackends(e.target.checked)}
              />
              <span>
                Users get a “My backends” page to register and sync their own
                backends (owned by them, credited in the fairness ledger).
                Meant for spoke / standalone boxes — on a hub keep this off:
                user capacity arrives through federation instead.
              </span>
            </label>
          </CheckboxField>
          <CheckboxField label="Allow private targets for user backends">
            {/* The why-this-is-disabled note rides the LABEL, not the input
                (#141): disabled form controls do not dispatch pointer
                events, so a title on the checkbox is never shown in
                Chromium/Safari — the flag would just look broken. */}
            <label
              className="checkbox-line"
              title={
                currentUserBackends
                  ? undefined
                  : 'Turn on user backend registration first — while that is off this flag is kept off'
              }
            >
              <input
                type="checkbox"
                // Gated on the master toggle: while user registration is off
                // this flag means nothing, and letting it be armed early
                // would pre-disable the SSRF guard for the moment someone
                // enables the feature. Disabled + visually off; a save that
                // turns the master off disarms it too (see settingsPut.ts).
                checked={currentUserBackends && currentUbAllowPrivate}
                disabled={!currentUserBackends}
                onChange={(e) => setUbAllowPrivate(e.target.checked)}
              />
              <span>
                By default user-supplied backend URLs may not point at link-local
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
          <LoadGate load={info} errorText="Could not load the public URLs.">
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
          </LoadGate>
        </section>
      </LoadGate>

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
/**
 * One useLoad feed rendered as early returns instead of a nested ternary
 * (#141): spinner while the first payload is in flight, a banner with a
 * retry when there is nothing to show, children once data exists. A failed
 * refresh that still has the previous payload keeps showing it — the same
 * degrade the settings form above already does with its own banner.
 */
function LoadGate({
  load,
  errorText,
  children,
}: {
  load: Pick<LoadState<unknown>, 'loading' | 'data' | 'error' | 'reload'>;
  errorText: string;
  children: ReactNode;
}) {
  if (load.loading && !load.data) return <Loading />;
  if (!load.data)
    return (
      <Banner>
        {load.error ?? errorText}{' '}
        <button className="btn small" onClick={() => load.reload()}>
          Retry
        </button>
      </Banner>
    );
  return <>{children}</>;
}

function TlsPanel() {
  const toast = useToast();
  const tls = useLoad(() => api.tls(), []);
  const [hosts, setHosts] = useState('');
  const [busy, setBusy] = useState(false);
  const [certPem, setCertPem] = useState('');
  // #93: the box carries the certificate's names instead of starting empty.
  // `held` means the box holds text a view load must not overwrite — what the
  // admin typed, or the names a mutation just committed while the view behind
  // it is stale. `keptSans` is the set the last DELETE removed: with no cert
  // left the server has nothing to read, and an immediate re-generate should
  // start from the old names, not from nothing.
  const [held, setHeld] = useState(false);
  const [keptSans, setKeptSans] = useState<string[]>([]);
  const [seed, setSeed] = useState<string | null>(null);
  const view: TlsView | null = tls.data;

  // Render-phase seed (the MyServers pattern): the box is adjusted before the
  // paint, so it never shows one frame of an empty list.
  const wanted = seedHosts(view, keptSans);
  if (!held && wanted !== seed) {
    setSeed(wanted);
    setHosts(wanted);
  }

  const generate = async (regenerate: boolean) => {
    const list = hosts
      .split(/[\n,]/)
      .map((h) => h.trim())
      .filter(Boolean);
    // The box is prefilled with the certificate's own names (#93), so an
    // empty one here is the admin having cleared it — the honest answer is
    // the refusal, never a silent fallback to a list nobody can see.
    if (list.length === 0) {
      toast.push('error', 'Enter at least one host name or IP.');
      return;
    }
    setBusy(true);
    try {
      const res = await api.tlsGenerate(list);
      toast.push(
        'success',
        regenerate ? 'Certificate regenerated.' : 'Certificate generated.',
      );
      setCertPem(res.cert_pem);
      // Await the refresh (#41, the #6 pattern): a failed re-read would
      // leave the OLD fingerprint on screen beside the success toast —
      // exactly the value peers pin, so staleness must be loud.
      let refreshed = true;
      try {
        await tls.reloadAsync();
      } catch (err: unknown) {
        refreshed = false;
        staleRefresh(toast, 'Generated', err);
      }
      // Hand the box back only once the re-read has landed (#93 review):
      // useLoad keeps the OLD view through and after a failed refetch, so
      // handing back before it re-seeded the box from that stale view — the
      // pre-generate names on screen, and they stayed when the reload failed.
      // Seeding to the committed list (not null) states what the cert holds
      // now: a fresh view that agrees confirms it, one that normalises the
      // names corrects it, and a view that never refreshed is not followed.
      const generated = sansText(list);
      setKeptSans([]);
      setSeed(generated);
      setHosts(generated);
      setHeld(!refreshed);
    } catch (err: unknown) {
      toast.push('error', errMsg(err));
    } finally {
      setBusy(false);
    }
  };

  const remove = async () => {
    setBusy(true);
    try {
      // Read the names BEFORE the delete: afterwards the server has no cert,
      // and the box would empty itself mid-rotation (#93).
      const deleted = view?.sans ?? [];
      await api.tlsDelete();
      toast.push('success', 'Certificate deleted.');
      setCertPem('');
      let refreshed = true;
      try {
        await tls.reloadAsync();
      } catch (err: unknown) {
        refreshed = false;
        staleRefresh(toast, 'Deleted', err);
      }
      // Same hand-back shape as generate (#93 review): the kept set is the
      // box's content now, and a view that never refreshed may not take it.
      const kept = sansText(deleted);
      setKeptSans(deleted);
      setSeed(kept);
      setHosts(kept);
      setHeld(!refreshed);
    } catch (err: unknown) {
      toast.push('error', errMsg(err));
    } finally {
      setBusy(false);
    }
  };

  if (tls.loading && !tls.data) return <Loading />;

  const configured = !!view?.configured;

  // One box for both states (#93): the certificate's names when there is a
  // cert, the just-deleted set when there just was one, empty on a fresh box.
  // Editable always — the seed is a starting point, never a locked field.
  const hostsBox = (
    <Field
      label={
        configured
          ? 'Host names / IPs (one per line — a re-issue carries these)'
          : 'Host names / IPs (one per line — the names peers dial)'
      }
    >
      <textarea
        className="input mono"
        rows={3}
        placeholder={'relay.example.fi\n192.0.2.10'}
        value={hosts}
        onChange={(e) => {
          setHeld(true);
          setHosts(e.target.value);
        }}
      />
    </Field>
  );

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
          {hostsBox}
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
                two-step arm the Delete beside it has — a single misclick used
                to break every federation connection at once (#50). Both carry
                the in-flight flag in their identity (#197): `disabled` alone
                would leave an arm made before the request landed waiting for
                one click when it lifts, and these two buttons share a row, so
                the action prefix keeps the two arms disjoint. */}
            <ConfirmButton
              identity={confirmKey('regenerate', busy ? 'busy' : undefined)}
              label={busy ? 'Working…' : 'Regenerate'}
              className="btn"
              disabled={busy}
              title="Re-issues the certificate for the host names in the box above; mints a new key pair, so every peer must re-pin the new fingerprint."
              onConfirm={() => generate(true)}
            />
            <ConfirmButton
              identity={confirmKey('delete', busy ? 'busy' : undefined)}
              label="Delete"
              onConfirm={remove}
              disabled={busy}
            />
          </div>
          <p className="dim">
            Regenerating replaces the key pair: existing connections are unaffected, but
            every peer must update its pin before it can reconnect. Deleting stops all
            TLS handshakes until a new certificate is generated. The box above starts
            from the certificate&apos;s current names (and from them again after a
            delete), so a rotation edits the old set instead of retyping it.
          </p>
        </div>
      ) : (
        <div className="form-stack">
          {hostsBox}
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
