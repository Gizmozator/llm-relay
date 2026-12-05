/** Safe localStorage access (#141). Private-mode / quota throws must never
 *  take the shell down — a browser that cannot store simply re-shows what it
 *  was meant to remember (the documented accepted degradation for
 *  per-browser dismissals). NoticeStack and VersionBanner each carried their
 *  own try/catch copy of this policy; this is the one place it lives. */

export function readStored(key: string): string | null {
  try {
    return window.localStorage.getItem(key);
  } catch {
    return null; // private-mode / quota throws: nothing is stored, nothing is remembered
  }
}

export function writeStored(key: string, value: string): void {
  try {
    window.localStorage.setItem(key, value);
  } catch {
    /* best-effort: the dismissal still applies for this session */
  }
}
