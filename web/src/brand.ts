// Brand name derived from the URL the dashboard is actually served on, so the
// logo and page title follow the deployment (and any future domain change)
// without hardcoding. Bare hosts only; dev hosts fall back to the project
// name (the documented design — scan2 #8: a raw address is not a brand).

/** True for the addresses a developer reaches this app on rather than a real
 *  deployment hostname: loopback (named or numeric, v4 or v6), the wildcard
 *  bind address, and mDNS `.local` names. Pure so node --test can pin it. */
export function isDevHost(raw: string): boolean {
  if (!raw) return true;
  // location.hostname serializes an IPv6 literal WITH brackets ("[::1]"), so
  // the bare ::1 branch would never match in a browser (#50 ocr).
  const host = raw.replace(/^\[(.*)\]$/, '$1');
  if (host === 'localhost' || host === '0.0.0.0' || host === '::' || host === '::1') return true;
  if (/^::ffff:/.test(host)) return true; // IPv4-mapped loopback, e.g. [::ffff:127.0.0.1]
  if (/^127\.\d+\.\d+\.\d+$/.test(host)) return true; // the whole 127/8, not just .1
  if (/^\d+\.\d+\.\d+\.\d+$/.test(host)) return true; // any bare IPv4: an address, not a name
  if (host.endsWith('.local')) return true;
  return false;
}

export function brandForHost(host: string): string {
  return isDevHost(host) ? 'llm-relay' : host;
}

export function brandName(): string {
  return brandForHost(window.location.hostname);
}
