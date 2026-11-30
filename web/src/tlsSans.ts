/**
 * #93: the TLS host-name box carries the certificate's names instead of
 * starting empty. Rotating a cert used to mean retyping every SAN from
 * memory (and a forgotten one breaks a pinned connector), so the box is
 * seeded from the current certificate — and after a delete, from the set that
 * was just there, kept client-side because the server no longer has a cert to
 * read. Pure module so the rule is testable without a DOM (the settingsPut.ts
 * pattern); Settings.tsx owns when it applies.
 */

/** The box's text for a set of SANs: one name per line, the shape the
 *  generate form parses (newline or comma). */
export function sansText(sans: string[] | undefined | null): string {
  return (sans ?? []).join('\n');
}

/**
 * What the box should show for the current view: the certificate's own names
 * when there is a certificate, otherwise the names kept from the one that was
 * just deleted. A cert always wins — the kept set is only the fallback for the
 * no-cert state, so a stale list can never be generated over a live cert.
 */
export function seedHosts(
  view: { sans?: string[] } | null | undefined,
  keptSans: string[],
): string {
  return sansText(view?.sans) || sansText(keptSans);
}
