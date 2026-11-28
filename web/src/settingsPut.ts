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
// 2. allow_private can never be ARMED by a save whose effective master is
//    off, and a save that TURNS the master off disarms the flag in the same
//    write. user_backends_allow_private only means something once users can
//    register servers at all — pre-setting it while the master is off would
//    silently pre-disable the SSRF guard for the moment someone flips the
//    master on. The pin is keyed on THIS save moving the master, never on
//    the loaded snapshot alone: a stale "master off" page that pins false
//    while the real master is on silently reverts a second admin's armed
//    relaxation (scan2 #58).
//    RESIDUAL RACE, client-side best effort (scan2 ocr round): the arming
//    path can only see THIS PAGE's master snapshot. A stale master-on page
//    can still arm the flag after another admin turned the master off —
//    the tri-state PUT cannot express "the server's master is off" from a
//    stale client, and AdminPutSettings has no cross-field check. The real
//    close is server-side: force the flag false whenever the effective
//    master is off. Until then this builder is honest about its limit.
import type { Settings, SettingsPutBody } from './api';

export interface SettingsEdits {
  /** Always sent: the server requires a valid code on every PUT. */
  currency: string;
  retentionDays?: number;
  versionWarn?: boolean;
  userBackends?: boolean;
  userBackendsAllowPrivate?: boolean;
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
  if (body.user_backends === false) {
    // THIS save turns the master off: disarm the relaxation in the same
    // write — that is the point (rule 2). The pin rides only when the save
    // itself moves the master to off; pinning off an untouched-but-stale
    // "master off" snapshot silently reverted a second admin's armed
    // relaxation (scan2 #58).
    body.user_backends_allow_private = false;
  } else if (
    master &&
    edits.userBackendsAllowPrivate !== undefined &&
    edits.userBackendsAllowPrivate !== loaded.user_backends_allow_private
  ) {
    body.user_backends_allow_private = edits.userBackendsAllowPrivate;
  }
  return body;
}
