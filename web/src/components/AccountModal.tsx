import { useState } from 'react';
import type { FormEvent } from 'react';
import { api, errMsg, MAX_PASSWORD_BYTES, MIN_PASSWORD_LEN, passwordTooLong, passwordTooShort } from '../api';

import { DISPLAY_NAME_MAX_BYTES, USERNAME_MAX_BYTES, utf8ByteLen } from '../format';
import { useAuth } from '../auth';
import { useToast } from './Toast';
import { Banner, Field, Modal } from './ui';

/** Account modal: username + display name + change password. */
export default function AccountModal({ onClose }: { onClose: () => void }) {
  const { user, refreshUser, logout } = useAuth();
  const toast = useToast();

  // --- username (#134) ---
  const [username, setUsername] = useState(user?.username ?? '');
  const [userBusy, setUserBusy] = useState(false);
  const [userError, setUserError] = useState<string | null>(null);

  const saveUsername = async (e: FormEvent) => {
    e.preventDefault();
    const next = username.trim();
    if (!next) {
      setUserError('Username is required.');
      return;
    }
    // The server counts UTF-8 BYTES on rename too (maxUsernameBytes), so
    // the client gate counts the same unit — a CJK name hits the cap
    // sooner than its character count suggests (#134).
    if (utf8ByteLen(next) > USERNAME_MAX_BYTES) {
      setUserError(
        `Username must fit in ${USERNAME_MAX_BYTES} bytes — CJK and emoji take up to 4 bytes each.`,
      );
      return;
    }
    setUserBusy(true);
    setUserError(null);
    try {
      const updated = await api.patchMe({ username: next });
      // The header/nav render the session user, so refreshing it here is
      // what shows the new name everywhere without a re-login (#134).
      refreshUser(updated);
      toast.push('success', `Username updated — you are “${updated.username}” now.`);
    } catch (err: unknown) {
      setUserError(errMsg(err));
    } finally {
      setUserBusy(false);
    }
  };

  // --- display name ---
  const [displayName, setDisplayName] = useState(user?.display_name ?? '');
  const [nameBusy, setNameBusy] = useState(false);
  const [nameError, setNameError] = useState<string | null>(null);

  const saveName = async (e: FormEvent) => {
    e.preventDefault();
    const next = displayName.trim();
    // The server caps the name at 64 UTF-8 BYTES (api.go), not 64
    // characters: a 22-char CJK name is 66 bytes, passed the old character
    // check, then died on the PATCH with a raw server error the user could
    // not reason about (scan2 #9). Count what the server counts.
    if (utf8ByteLen(next) > DISPLAY_NAME_MAX_BYTES) {
      setNameError(
        `Display name must fit in ${DISPLAY_NAME_MAX_BYTES} bytes — CJK and emoji take up to 4 bytes each.`,
      );
      return;
    }
    setNameBusy(true);
    setNameError(null);
    try {
      const updated = await api.patchMe({ display_name: next });
      refreshUser(updated);
      toast.push('success', 'Display name updated.');
    } catch (err: unknown) {
      setNameError(errMsg(err));
    } finally {
      setNameBusy(false);
    }
  };

  // --- change password ---
  const [oldPw, setOldPw] = useState('');
  const [newPw, setNewPw] = useState('');
  const [confirmPw, setConfirmPw] = useState('');
  const [pwBusy, setPwBusy] = useState(false);
  const [pwError, setPwError] = useState<string | null>(null);

  const changePw = async (e: FormEvent) => {
    e.preventDefault();
    setPwError(null);
    if (passwordTooShort(newPw)) {
      setPwError(`New password must be at least ${MIN_PASSWORD_LEN} bytes.`);
      return;
    }
    if (passwordTooLong(newPw)) {
      setPwError(`New password must be at most ${MAX_PASSWORD_BYTES} bytes (the server hash limit).`);
      return;
    }
    if (newPw !== confirmPw) {
      setPwError('New passwords do not match.');
      return;
    }
    setPwBusy(true);
    try {
      // The server revokes every earlier JWT on a password change (the
      // per-user token epoch, #57), so this session is already dead — the call is
      // made with noSessionClear to keep api from hijacking the logout,
      // and we sign out explicitly here instead of letting the next poll
      // 401 into a misleading "Session expired" on /login.
      await api.changePassword(oldPw, newPw);
      setOldPw('');
      setNewPw('');
      setConfirmPw('');
      toast.push('success', 'Password changed — sign in again.');
      logout();
    } catch (err: unknown) {
      setPwError(errMsg(err));
    } finally {
      setPwBusy(false);
    }
  };

  return (
    <Modal title="Account" onClose={onClose}>
      <form className="form-stack account-section" onSubmit={saveUsername}>
        <h4>Username</h4>
        {userError && <Banner>{userError}</Banner>}
        <Field label="Sign-in name">
          <input
            className="input"
            // Character cap: the loose first gate in UTF-16 units — the real
            // rule is the byte check in saveUsername (#134), same split as
            // the display name below.
            maxLength={USERNAME_MAX_BYTES}
            autoComplete="off"
            value={username}
            // Lock the field while the rename is in flight (#141 discipline):
            // typing during the round-trip must not be silently discarded.
            disabled={userBusy}
            onChange={(e) => {
              setUsername(e.target.value);
              setUserError(null);
            }}
          />
        </Field>
        <div>
          <button
            className="btn primary"
            type="submit"
            disabled={userBusy || !username.trim() || username.trim() === user?.username}
          >
            {userBusy ? 'Saving…' : 'Save'}
          </button>
        </div>
      </form>

      <hr className="divider" />

      <form className="form-stack account-section" onSubmit={saveName}>
        <h4>Display name</h4>
        {nameError && <Banner>{nameError}</Banner>}
        <Field label="Shown in the dashboard">
          <input
            className="input"
            // Character cap: a loose first gate in UTF-16 units — the real
            // rule is the byte check in saveName (the units differ on
            // purpose; the number is shared, the semantics are not).
            maxLength={DISPLAY_NAME_MAX_BYTES}
            value={displayName}
            placeholder={user?.username ?? ''}
            // The PATCH captured `next` at submit time, so typing during the
            // round-trip was silently discarded while the toast still claimed
            // success — lock the field while it is in flight (#141).
            disabled={nameBusy}
            // A fixed input must not keep the old complaint on screen (#141).
            onChange={(e) => {
              setDisplayName(e.target.value);
              setNameError(null);
            }}
          />
        </Field>
        <div>
          <button className="btn primary" type="submit" disabled={nameBusy}>
            {nameBusy ? 'Saving…' : 'Save'}
          </button>
        </div>
      </form>

      <hr className="divider" />

      <form className="form-stack account-section" onSubmit={changePw}>
        <h4>Change password</h4>
        {pwError && <Banner>{pwError}</Banner>}
        <Field label="Current password">
          <input
            className="input"
            type="password"
            autoComplete="current-password"
            value={oldPw}
            onChange={(e) => setOldPw(e.target.value)}
          />
        </Field>
        {/* The limit is the imported constant, not a hand-typed 8 that would
            keep lying after the server rule moves (#50). */}
        <Field label={`New password (min ${MIN_PASSWORD_LEN} bytes)`}>
          <input
            className="input"
            type="password"
            autoComplete="new-password"
            // bcrypt's 72-byte input limit, so a long pasted passphrase is
            // caught here instead of as a raw server 400 (#141).
            maxLength={MAX_PASSWORD_BYTES}
            value={newPw}
            onChange={(e) => {
              setNewPw(e.target.value);
              setPwError(null);
            }}
          />
        </Field>
        <Field label="Confirm new password">
          <input
            className="input"
            type="password"
            autoComplete="new-password"
            maxLength={MAX_PASSWORD_BYTES}
            value={confirmPw}
            onChange={(e) => {
              setConfirmPw(e.target.value);
              setPwError(null);
            }}
          />
        </Field>
        <div>
          <button className="btn primary" type="submit" disabled={pwBusy || !oldPw || !newPw || !confirmPw}>
            {pwBusy ? 'Changing…' : 'Change password'}
          </button>
        </div>
      </form>
    </Modal>
  );
}
