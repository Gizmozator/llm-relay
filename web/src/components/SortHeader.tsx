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
//
// #218 finished that move for assistive tech: NVDA/JAWS do not reliably
// voice a button's `title`, so the diagnostic also rides a visually-hidden
// element the button DESCRIBES by id — part of the accessible DESCRIPTION,
// never the NAME. `title` stays for pointer users: hover is what a
// description cannot give them, and an AT pairing that voices both hears
// the sentence twice — redundant, never wrong.
import { useId, type ReactNode } from 'react';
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
  /** Rendered on the focusable button, not the header cell (#211), and
   *  described to AT from a hidden element (#218). */
  title?: string;
  /** Extra header content under the button (the "per 1M tokens" sub-line). */
  children?: ReactNode;
}) {
  const announced = sort.ariaSort(colKey);
  const arrow = announced === 'ascending' ? '▲' : announced === 'descending' ? '▼' : '↕';
  // Unique per instance: History alone stacks ~ten of these, and two
  // elements answering one id would describe whichever the UA picks first.
  const tipId = `${useId()}-th-tip`;
  return (
    <th scope="col" className={className} aria-sort={announced}>
      {/* #211: `title` rides the button, not the header cell. A header cell is
          not focusable, and an ancestor's `title` is not part of a descendant's
          accessible name, so on the header it was a diagnostic (History's
          "Currency unknown — model summary failed: …") a pointer could surface
          and a keyboard user never could. The button is the one thing in this
          cell they can reach. #218: the button's `title` alone is still not
          enough — most readers never voice it — so the same text also rides
          the hidden element below, which the button describes by id. */}
      <button type="button" className="th-sort" onClick={() => sort.toggle(colKey)} title={title} aria-describedby={title ? tipId : undefined}>
        {label}
        <span aria-hidden="true" className={`th-arrow${announced === 'none' ? ' th-arrow-idle' : ''}`}>
          {arrow}
        </span>
      </button>
      {/* #218: the description, OUTSIDE the button — inside it, this text
          would become part of the accessible NAME the column announces, and
          the diagnostic is a description, not a label. */}
      {title ? <span id={tipId} className="visually-hidden">{title}</span> : null}
      {children}
    </th>
  );
}
