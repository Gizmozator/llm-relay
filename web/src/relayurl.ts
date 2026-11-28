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

/** The API prefix every OpenAI-compatible endpoint sits under. Owned here so
 *  a prefix change is one edit, not a grep across pages (ocr #28). */
export const API_V1_SUFFIX = '/v1';

/** `<root>/<path>` against the server root; '' when no public URL is
 *  configured. `path` is relative and must not start with a slash. */
export function relayUrl(root: string | null | undefined, path: string): string {
  const base = relayBase(root);
  return base ? `${base}/${path}` : '';
}

/** `<root>/v1/<path>`; '' when no public URL is configured. */
export function apiUrl(root: string | null | undefined, path: string): string {
  return relayUrl(root, `${API_V1_SUFFIX.slice(1)}${path ? `/${path}` : ''}`);
}

/** The OpenAI-compatible base URL clients point at (`<root>/v1`); '' when
 *  no public URL is configured. */
export function apiBaseUrl(relayUrl: string | null | undefined): string {
  return apiUrl(relayUrl, '');
}

/** The stand-in key every example snippet shows. */
export const KEY_PLACEHOLDER = 'sk-YOUR_KEY';

/** The value of the `Authorization` header — what a JSON config (MCP client
 *  config, an app's settings field) wants. */
export const AUTH_VALUE = `Bearer ${KEY_PLACEHOLDER}`;

/** The whole `Authorization` header LINE — what `curl -H` wants. Feeding this
 *  to a JSON header map duplicates the name into the value and every request
 *  comes back 401 (ocr #39, the one bug this split exists to prevent). */
export const AUTH_HEADER = `Authorization: ${AUTH_VALUE}`;
