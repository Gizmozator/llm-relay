// The "Report wrong detection" dialog (#132): what the engine actually
// replied for this model, so a wrong auto-detection (#129) can be reported
// with its evidence instead of a guess about it.
//
// Three things the operator needs, in one place:
//   - the raw /v1/models entry the detector crawled, formatted and copyable
//     (the store keeps a bounded copy per model; nothing here re-reads the
//     engine, so the dialog works while the engine is down);
//   - the detected pair + source it was read from, so the report names the
//     guess that is wrong;
//   - a link that opens the project's issue tracker with the model and the
//     pair already typed in. The link target comes from /api/version
//     `issues_url` — the bundle carries no copy of the repo path (#97 rule),
//     and the JSON rides the Copy button rather than the URL.
import { useState } from 'react';
import { api } from '../api';
import type { CatalogModel } from '../api';
import { copyToClipboard } from '../format';
import { useLoad } from '../useLoad';
import { detectionIssue, formatRawEntry, issuesHref, modalityLabel } from '../rawentry';
import { Banner, Loading, Modal } from './ui';

export function RawEntryModal({ m, onClose }: { m: CatalogModel; onClose: () => void }) {
  // The stored entry for THIS row, and the tracker address the server serves.
  // Both are one-shot loads: the entry only changes on a probe or a re-detect,
  // and the repo path never changes at runtime.
  const entry = useLoad(() => api.modelRawEntry(m.id), [m.id]);
  const version = useLoad(() => api.version(), []);
  // Copy feedback stays local to the dialog (it is about this text, and it
  // expires when the dialog closes — no toast outliving its subject).
  const [copyNote, setCopyNote] = useState<string | null>(null);

  const data = entry.data;
  const hasEntry = data?.stored === true;
  const href = issuesHref(version.data?.issues_url, detectionIssue(m));

  const copy = async () => {
    if (!data?.stored) return;
    const ok = await copyToClipboard(data.raw);
    setCopyNote(ok ? 'Copied — paste it into the report.' : 'Copy failed — select the text below and copy it manually.');
  };

  return (
    <Modal title={`Report wrong detection — ${m.name}`} onClose={onClose} wide>
      <p className="dim drawer-meta">
        backend <b>{m.backend_name}</b> · upstream <span className="mono">{m.upstream_model}</span>
      </p>
      <p className="dim drawer-meta">
        detected <b>{modalityLabel(m)}</b>
      </p>

      {entry.loading && data === null && <Loading label="Reading the stored entry…" />}
      {entry.error && <Banner>Could not read the stored entry ({entry.error}).</Banner>}
      {version.error && (
        <Banner>Could not read the issue-tracker address ({version.error}).</Banner>
      )}

      {data !== null && !data.stored && (
        <Banner kind="info">
          No engine entry is stored for this model — the row predates this feature, or it has
          not been probed since. Close this dialog and use <b>Re-detect from engine</b>: it
          re-reads the live <span className="mono">/v1/models</span> entry, stores it, and this
          dialog then has the evidence to show.
        </Banner>
      )}

      {data !== null && data.stored && (
        <>
          {data.truncated && (
            <Banner kind="info">
              This entry was larger than the stored cap, so what follows is a marked prefix of
              what the engine replied. Copy carries exactly what is stored.
            </Banner>
          )}
          <pre className="raw-entry-json" tabIndex={0}>{formatRawEntry(data.raw)}</pre>
        </>
      )}

      <div className="modal-actions raw-entry-actions">
        {copyNote && <span className="dim raw-entry-note">{copyNote}</span>}
        <button type="button" className="btn small" disabled={!hasEntry} onClick={() => void copy()}>
          Copy JSON
        </button>
        {href !== null ? (
          <a className="btn small" href={href} target="_blank" rel="noreferrer">
            File a report
          </a>
        ) : (
          // The /api/version load is async: while it is in flight href is
          // null but nothing has been proven yet — the definitive "no
          // address" note may only render once the load settled without one
          // (#140; kept a flat condition, not a nested ternary).
          !version.loading && (
            <span className="dim raw-entry-note">No issue-tracker address from this server.</span>
          )
        )}
        <button type="button" className="btn small" onClick={onClose}>
          Close
        </button>
      </div>
    </Modal>
  );
}
