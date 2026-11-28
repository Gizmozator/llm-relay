/**
 * The relay's public URLs in one place (#50). Three pages derived the
 * client-facing base URL by hand — trim the trailing slashes, append /v1 —
 * and the example key placeholder was typed five times over; a change to
 * either had no single home. Pure leaf module, so node --test can pin it.
 */

/** Server root as PUBLIC_RELAY_URL declares it (no trailing slash); '' when
 *  the admin has not configured one, so callers show their own hint. */
export function relayBase(relayUrl: string | null | undefined): string {
  return (relayUrl ?? '').replace(/\/+$/, '');
}

/** The OpenAI-compatible base URL clients point at (`<root>/v1`); '' when
 *  no public URL is configured. */
export function apiBaseUrl(relayUrl: string | null | undefined): string {
  const base = relayBase(relayUrl);
  return base ? `${base}/v1` : '';
}

/** The stand-in key every example snippet shows. */
export const KEY_PLACEHOLDER = 'sk-YOUR_KEY';
