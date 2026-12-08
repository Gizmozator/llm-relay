// A sortable column header (#189). One component so the rule that matters —
// `aria-sort` sits on the <th> and carries the ACTIVE direction from the
// hook, never a constant — lives in one file instead of being hand-copied
// onto four tables. A `th` that always says "ascending" is worse than no
// attribute at all: it lies to a screen reader about the order it is reading,
// so the value is taken from `sort.ariaSort(key)` and 'none' is what every
// inactive column announces.
//
// The label is a real <button>, so the order is reachable from the keyboard
// (a clickable <th> with role games is the worse alternative the #53/#55
// reworks already rejected for rows). The arrow is decoration: the direction
// is announced by aria-sort, not by a glyph.
//
// #191 added `scope="col"` here, for the same reason the component exists at
// all: every sortable column IS a column header, so the rule is stated once
// instead of being hand-copied onto every call site, where one forgotten `scope`
// would leave a row of numbers announcing itself with no label.
//
// #211 moved `title` off the <th> and onto that button: an explanation on an
// element nobody can focus is an explanation only a mouse can ask for.
import type { ReactNode } from 'react';
import type { SortHandle } from '../useSort';

export function SortHeader<T>({
  sort,
  colKey,
  label,
  className,
  title,
  children,
}: {
  sort: SortHandle<T>;
  /** The column's id in the page's `useSort` column list. */
  colKey: string;
  label: string;
  /** Kept on the <th> (`.num` right-aligns the column; the shed classes too). */
  className?: string;
  /** Rendered on the focusable button, not the header cell (#211). */
  title?: string;
  /** Extra header content under the button (the "per 1M tokens" sub-line). */
  children?: ReactNode;
}) {
  const announced = sort.ariaSort(colKey);
  const arrow = announced === 'ascending' ? '▲' : announced === 'descending' ? '▼' : '↕';
  return (
    <th scope="col" className={className} aria-sort={announced}>
      {/* #211: `title` rides the button, not the header cell. A header cell is
          not focusable, and an ancestor's `title` is not part of a descendant's
          accessible name, so on the header it was a diagnostic (History's
          "Currency unknown — model summary failed: …") a pointer could surface
          and a keyboard user never could. The button is the one thing in this
          cell they can reach. */}
      <button type="button" className="th-sort" onClick={() => sort.toggle(colKey)} title={title}>
        {label}
        <span aria-hidden="true" className={`th-arrow${announced === 'none' ? ' th-arrow-idle' : ''}`}>
          {arrow}
        </span>
      </button>
      {children}
    </th>
  );
}
