/**
 * Paging math shared by the paged tables (ticket #41): one place for the
 * ceil-and-clamp rule so the page clamp cannot drift per page
 * (pagination.test.ts).
 */
export function pageCount(total: number, pageSize: number): number {
  // Total function (#41 ocr round): a non-positive page size would divide
  // to Infinity/NaN and silently disable the clamp this helper exists to
  // enforce — today every caller passes a literal, tomorrow one may not.
  if (!(pageSize > 0)) return 1;
  return Math.max(1, Math.ceil(Math.max(0, total) / pageSize));
}

/** Clamp a requested page into [1, pageCount(total, pageSize)]. */
export function clampPage(page: number, total: number, pageSize: number): number {
  const p = Number.isFinite(page) ? Math.max(1, page) : 1;
  return Math.min(p, pageCount(total, pageSize));
}
