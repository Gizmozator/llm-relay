// The admin catalog's text filter (#190). A hub materializes one row per peer
// model, so the Model catalog is a scroll-and-scan page; this is a client-side
// filter over the rows the page already has.
//
// It is deliberately a function over an ALREADY MERGED list, not a second
// pass over the raw feeds: AdminModels reconciles confirmed PATCHes against
// each fresh list with mergePendingPatches, and that reconcile retires a
// pending edit whose row is missing from the list it is given. Filter before
// the merge and hiding a row is the same thing as deleting it — the held edit
// is dropped and the next poll reverts the value the operator just set. Run
// after the merge and the row is only hidden: the edit stays held, and the
// value is still there when the filter is cleared.

/** The fields a catalog row must expose to be filterable (CatalogModel does). */
export interface FilterableModel {
  name: string;
  alias?: string;
  backend_name: string;
  upstream_model: string;
}

/** The fields the box searches: the public name, the alias, the backend (a
 *  federation row names the peer there) and the upstream model id the engine
 *  actually serves. Joined with newlines so a term cannot match across two
 *  fields and report a row that does not contain it. */
const haystack = (m: FilterableModel): string =>
  `${m.name}\n${m.alias ?? ''}\n${m.backend_name}\n${m.upstream_model}`;

/**
 * Rows whose name / alias / backend / upstream contain every whitespace-
 * separated term of `query`, case-insensitively (so `qwen coder` narrows and
 * `CODER ` matches what `coder ` does). Surrounding and repeated whitespace is
 * ignored; an empty or whitespace-only query returns every row.
 */
export function filterCatalog<T extends FilterableModel>(rows: readonly T[], query: string): T[] {
  const terms = query.trim().toLowerCase().split(/\s+/).filter((t) => t !== '');
  if (terms.length === 0) return rows.slice();
  return rows.filter((m) => {
    const hay = haystack(m).toLowerCase();
    return terms.every((t) => hay.includes(t));
  });
}

/**
 * The "showing N of M" line beside the panel head, honest in the three states
 * that can lie:
 *
 * - no filter: the count is the whole catalog, and says so rather than
 *   pretending a filter narrowed nothing;
 * - a filter that matches: `N of M`, so a poll that changes M changes the
 *   line with it;
 * - a filter that matches nothing: it names the filter and the catalog size,
 *   because "0 models" would read as an empty catalog — the operator has
 *   models, they are just not what they typed.
 *
 * The empty catalog is its own copy: the page renders the "no models in the
 * catalog" empty state for it, and this line never claims a filter emptied
 * something that was already empty.
 */
export function catalogCountLine(shown: number, total: number, query: string): string {
  const models = (n: number) => `${n} model${n === 1 ? '' : 's'}`;
  const q = query.trim();
  if (total === 0) return 'The catalog is empty — add a backend and sync its models.';
  if (q === '') return `Showing all ${models(total)}`;
  if (shown === 0) return `No model matches “${q}” — the catalog still has ${models(total)}`;
  return `Showing ${shown} of ${models(total)}`;
}
