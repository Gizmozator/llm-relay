// The admin Settings page's PUT payload, built as a pure function so the two
// safety rules are unit-testable (node --test, no DOM harness here):
//
// 1. Send only what changed. The server treats an absent optional field as
//    "leave alone"; a page that always sends all five values can silently
//    revert a second admin's concurrent change (stale-false overwrite). So
//    every optional field rides only when the admin actually moved it away
//    from the loaded value. `currency` is the exception: the server requires
//    it on every PUT.
//
// 2. allow_private can never be armed while the master toggle is off.
//    user_backends_allow_private only means something once users can register
//    servers at all — pre-setting it while user_backends is off would
//    silently pre-disable the SSRF guard for the moment someone flips the
//    master on. So whenever the EFFECTIVE master (this save's value, else the
//    loaded one) is off, the body pins the flag false, changed or not.
import type { Settings } from './api';

export interface SettingsEdits {
  /** Always sent: the server requires a valid code on every PUT. */
  currency: string;
  retentionDays?: number;
  versionWarn?: boolean;
  userBackends?: boolean;
  userBackendsAllowPrivate?: boolean;
}

export interface SettingsPutBody {
  currency: string;
  retention_days?: number;
  version_warn?: boolean;
  user_backends?: boolean;
  user_backends_allow_private?: boolean;
}

export function buildSettingsPut(loaded: Settings, edits: SettingsEdits): SettingsPutBody {
  const body: SettingsPutBody = { currency: edits.currency };
  if (edits.retentionDays !== undefined && edits.retentionDays !== loaded.retention_days) {
    body.retention_days = edits.retentionDays;
  }
  if (edits.versionWarn !== undefined && edits.versionWarn !== loaded.version_warn) {
    body.version_warn = edits.versionWarn;
  }
  if (edits.userBackends !== undefined && edits.userBackends !== loaded.user_backends) {
    body.user_backends = edits.userBackends;
  }
  // The effective master: what this save leaves the toggle at.
  const master = edits.userBackends ?? loaded.user_backends;
  if (!master) {
    // Master off: pin the relaxation off too, even when untouched — that is
    // the point (rule 2). Writing false over a stored false is idempotent.
    body.user_backends_allow_private = false;
  } else if (
    edits.userBackendsAllowPrivate !== undefined &&
    edits.userBackendsAllowPrivate !== loaded.user_backends_allow_private
  ) {
    body.user_backends_allow_private = edits.userBackendsAllowPrivate;
  }
  return body;
}
