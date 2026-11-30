// Ticket #90: role=hub now REQUIRES a federation name (the identity every
// spoke and peer sees). Switching the role select to hub with an empty name
// field pre-fills a friendly, editable suggestion so the operator can accept
// one keystroke instead of inventing a label: adjective-animal-nn, a slug
// that is unique enough for one box and readable in the topbar chip. The
// generator takes its randomness as a parameter so tests pin it for real.
const ADJECTIVES = [
  'amber', 'brisk', 'calm', 'crisp', 'dusky', 'earnest', 'fuzzy', 'gilded',
  'hazy', 'iron', 'jolly', 'lively', 'mellow', 'noble', 'oaken', 'polar',
  'quiet', 'rapid', 'sable', 'tidal', 'umber', 'vivid', 'warm', 'zesty',
];
const ANIMALS = [
  'otter', 'falcon', 'badger', 'lynx', 'heron', 'marten', 'walrus', 'ibex',
  'condor', 'vole', 'elk', 'seal', 'wren', 'fox', 'owl', 'bison',
];

/** suggestFedName builds an "adjective-animal-nn" slug (nn = 01..99).
 *  rand is injectable for tests; it defaults to Math.random. */
export function suggestFedName(rand: () => number = Math.random): string {
  const pick = <T,>(xs: T[]): T => xs[Math.floor(rand() * xs.length) % xs.length];
  const nn = String(1 + Math.floor(rand() * 99)).padStart(2, '0');
  return `${pick(ADJECTIVES)}-${pick(ANIMALS)}-${nn}`;
}
