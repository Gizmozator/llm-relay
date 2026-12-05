import { useState } from 'react';
import type { FormEvent } from 'react';
import { api, errMsg, MAX_PASSWORD_BYTES, MIN_PASSWORD_LEN, passwordTooLong, passwordTooShort } from '../api';
import { DISPLAY_NAME_MAX_BYTES, utf8ByteLen } from '../format';
import { useAuth } from '../auth';
import { useToast } from './Toast';
import { Banner, Field, Modal } from './ui';

/** Account modal: display name + change password. */
export default function AccountModal({ onClose }: { onClose: () => void }) {
  const { user, refreshUser, logout } = useAuth();
  const toast = useToast();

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
      const updated = await api.patchMe(next);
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
      setPwError(`New password must be at least ${MIN_PASSWORD_LEN} characters.`);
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
            onChange={(e) => setDisplayName(e.target.value)}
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
        <Field label={`New password (min ${MIN_PASSWORD_LEN} chars)`}>
          <input
            className="input"
            type="password"
            autoComplete="new-password"
            value={newPw}
            onChange={(e) => setNewPw(e.target.value)}
          />
        </Field>
        <Field label="Confirm new password">
          <input
            className="input"
            type="password"
            autoComplete="new-password"
            value={confirmPw}
            onChange={(e) => setConfirmPw(e.target.value)}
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
