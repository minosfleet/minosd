// One table for every long list: rows come from the server a page at a time
// as the viewer scrolls, sorting and filtering are parameters of the request,
// and at most MAX_ROWS rows are in the page however long the list is. Rows
// are ROW_HEIGHT pixels and the table has a fixed height, so nothing moves
// when data arrives. The viewer may change the width of each column
// (src/table/columns.tsx); the widths never depend on the data.

import { useVirtualizer } from "@tanstack/react-virtual";
import { useEffect, useRef, useState, type KeyboardEvent, type ReactNode } from "react";
import { Link, useNavigate } from "react-router";

import { useServerPages, type FetchPage } from "../api/paged";
import { useListKeys } from "../shell/keys";
import { ColGroup, Resizer, useColumnWidths, type ColumnWidths } from "./columns";
import { openRowMenu, opensRow } from "./rowClick";

export const ROW_HEIGHT = 32;
export const HEAD_HEIGHT = 30;
/** The most rows the table keeps in the page (the budget of docs/adr/0008: 60). */
export const MAX_ROWS = 60;
/** Rows kept beyond each edge of the box however tall the window. */
const MIN_OVERSCAN = 2;
/**
 * The tallest the table's box gets: a box this tall shows at most
 * MAX_ROWS - 2 * MIN_OVERSCAN rows (one of them cut at each edge), so the
 * cap never removes a row the viewer should see. In a taller window the
 * table stops at this height.
 */
export const MAX_HEIGHT = (MAX_ROWS - 2 * MIN_OVERSCAN - 1) * ROW_HEIGHT;

export interface Column<T> {
  id: string;
  header: string;
  /** What the header cell shows, when it is more than the header text. */
  head?: ReactNode;
  /** A class for the column's cells. */
  className?: string;
  /**
   * A CSS width; widths are fixed so that data never moves the columns. A
   * column without one takes the width the others leave. A column of dates
   * takes one of the widths of src/table/widths.ts, which never cut them.
   */
  width?: string;
  /** For a column without a width: the least it keeps; the table scrolls sideways below it. */
  min?: string;
  align?: "r";
  /** The API's sort value for this column, ascending; "-" + it is descending. */
  sort?: string;
  cell(row: T): ReactNode;
}

export interface VirtualTableProps<T> {
  /** The accessible name of the table. */
  label: string;
  /** Identifies the list with its sort and filters; a new key reads anew. */
  queryKey: readonly unknown[];
  fetchPage: FetchPage<T>;
  /**
   * False while the filter cannot be sent (it does not parse): no row is
   * shown then, not even the rows of an earlier filter kept in the cache,
   * and no count is told.
   */
  enabled?: boolean;
  /** What the table says while it is not enabled; by default that the filter is not valid. */
  disabledText?: ReactNode;
  columns: Column<T>[];
  rowKey(row: T): string;
  /**
   * The address a row opens; its first cell links there, and a click
   * anywhere else on the row that is not on a control of its own goes there
   * too (src/table/rowClick.ts). Without it a row opens nothing, and j and
   * k move the focus to the row itself.
   */
  rowHref?(row: T): string;
  /** The current sort, as the API names it. */
  sort: string;
  onSort(sort: string): void;
  /** The table's height, as CSS. */
  height: string;
  empty: ReactNode;
  /** Told how many rows are loaded and whether the server has more. */
  onLoaded?(loaded: number, more: boolean): void;
  /** Told the rows read so far, each time they change: for a column that reads more about them. */
  onRows?(rows: T[]): void;
  /** Whether j, k and Enter act on this table. */
  keyboard?: boolean;
  /** A last row, shown once the server has no more pages: what lies beyond the list. */
  endRow?: ReactNode;
  /** The key of the row to start on, when it is among the rows read (an address that names one). */
  initialKey?: string | undefined;
  /** A class of a row, next to its own: a tint for a row with a problem, or the row that is open beside the table. */
  rowClass?(row: T): string | undefined;
  /** A class for the scrolling box, next to "tw". */
  className?: string;
  /** The height of the header row, when it is taller than HEAD_HEIGHT. */
  headHeight?: number;
  /** What the viewer's column widths are kept under; by default the column ids. */
  widthsKey?: string;
  /** The height of a row in pixels, when it is taller than ROW_HEIGHT (set --row to match in the styles). */
  rowHeight?: number;
  /** For tests, which have no layout: the size of the scrolling box. */
  initialRect?: { width: number; height: number };
}

/** The rows of a table that is not enabled: one array, so that it never reads as new. */
const NO_ROWS: never[] = [];

export function VirtualTable<T>(p: VirtualTableProps<T>) {
  const scroller = useRef<HTMLDivElement>(null);
  const navigate = useNavigate();
  const cols = useColumnWidths(p.columns, p.widthsKey);
  const off = p.enabled === false;
  const q = useServerPages(p.queryKey, p.fetchPage, !off);
  const { isFetchingNextPage, fetchNextPage } = q;
  // A filter that does not parse falls back to no parameters: the rows in
  // the cache for those are the whole list, and are not this filter's.
  const rows = off ? (NO_ROWS as T[]) : q.rows;
  const hasNextPage = !off && q.hasNextPage;
  const [cursor, setCursor] = useState(-1);
  const focusCursor = useRef(false);
  // When a key last opened a row's menu (the menu of a row, src/ui/menu.tsx).
  const menuKeyAt = useRef(-Infinity);

  const endRow = !hasNextPage && rows.length > 0 && p.endRow ? p.endRow : null;
  const count = rows.length + (hasNextPage || endRow ? 1 : 0);
  // The box is never taller than the window or than MAX_HEIGHT, so the rows
  // that fit in it, plus the overscan on both sides, stay within MAX_ROWS.
  const rowH = p.rowHeight ?? ROW_HEIGHT;
  const maxH = (MAX_ROWS - 2 * MIN_OVERSCAN - 1) * rowH;
  const box = Math.min(p.initialRect?.height ?? window.innerHeight, maxH);
  const visible = Math.ceil(box / rowH) + 1;
  const overscan = Math.max(MIN_OVERSCAN, Math.floor((MAX_ROWS - visible) / 2));
  const v = useVirtualizer({
    count,
    getScrollElement: () => scroller.current,
    estimateSize: () => rowH,
    overscan,
    scrollPaddingStart: p.headHeight ?? HEAD_HEIGHT,
    // Without layout (tests), the box keeps the size it was given.
    ...(p.initialRect ? fixedRect(p.initialRect) : {}),
  });
  // Never more than MAX_ROWS rows in the page. With the height capped above
  // this cuts nothing; it holds the budget if a box is ever made taller.
  const items = v.getVirtualItems().slice(0, MAX_ROWS);
  const last = items.at(-1)?.index ?? -1;

  // The next page is asked for before the viewer reaches the end.
  useEffect(() => {
    if (hasNextPage && !isFetchingNextPage && last >= rows.length - 20) {
      void fetchNextPage();
    }
  }, [hasNextPage, isFetchingNextPage, last, rows.length, fetchNextPage]);

  const { onLoaded } = p;
  const ready = q.isSuccess && !off;
  useEffect(() => {
    if (ready) {
      onLoaded?.(rows.length, Boolean(hasNextPage));
    }
  }, [onLoaded, ready, rows.length, hasNextPage]);
  const { onRows } = p;
  useEffect(() => {
    onRows?.(rows);
  }, [onRows, rows]);

  // A new sort or filter starts at the top with no row chosen.
  const keyText = JSON.stringify(p.queryKey);
  useEffect(() => {
    setCursor(-1);
    scroller.current?.scrollTo?.({ top: 0 });
  }, [keyText]);

  // A row the address names is the chosen one once it is read; the
  // viewer's own choice is not overridden.
  const { initialKey, rowKey } = p;
  const started = useRef(false);
  useEffect(() => {
    if (started.current || !initialKey || cursor >= 0) {
      return;
    }
    const at = rows.findIndex((r) => rowKey(r) === initialKey || rowKey(r).startsWith(initialKey));
    if (at >= 0) {
      started.current = true;
      setCursor(at);
    }
  }, [initialKey, rows, rowKey, cursor]);

  // After j or k, the chosen row's link takes the focus, so a screen reader
  // reads the row and Enter opens it.
  useEffect(() => {
    if (!focusCursor.current || cursor < 0) {
      return;
    }
    focusCursor.current = false;
    const row = scroller.current?.querySelector<HTMLElement>(`tr[data-index="${cursor}"]`);
    (row?.querySelector<HTMLElement>("a") ?? row)?.focus({ preventScroll: true });
  }, [cursor, items]);

  useListKeys(
    {
      move(delta) {
        if (!rows.length) {
          return;
        }
        const next = Math.min(rows.length - 1, Math.max(0, cursor + delta));
        focusCursor.current = true;
        setCursor(next);
        v.scrollToIndex(next, { align: "auto" });
      },
      // The row's own link does the navigation.
      open() {
        scroller.current?.querySelector<HTMLElement>(`tr[data-index="${cursor}"] a`)?.click();
      },
    },
    p.keyboard ?? true,
  );

  const top = items[0]?.start ?? 0;
  const bottom = Math.max(0, v.getTotalSize() - (items.at(-1)?.end ?? 0));
  const span = p.columns.length;

  return (
    <div className={p.className ? `tw ${p.className}` : "tw"} ref={scroller} style={{ height: p.height, maxHeight: maxH }}>
      <table
        className="t"
        {...cols.table}
        aria-label={p.label}
        aria-rowcount={hasNextPage ? -1 : rows.length + 1 + (endRow ? 1 : 0)}
        aria-busy={q.isFetching || undefined}
      >
        <ColGroup cols={cols} />
        <thead>
          <tr aria-rowindex={1} style={p.headHeight ? { height: p.headHeight } : undefined}>
            {p.columns.map((c) => (
              <HeaderCell key={c.id} column={c} sort={p.sort} onSort={p.onSort} cols={cols} />
            ))}
          </tr>
        </thead>
        <tbody>
          {top > 0 && (
            <tr className="pad" aria-hidden="true">
              <td colSpan={span} style={{ height: top }} />
            </tr>
          )}
          {/* Each state its own row, so that one never turns into another in place. */}
          {off ? (
            <tr key="off">
              <td colSpan={span} className="empty">
                {p.disabledText ?? "No rows: the filter is not valid. Fix it above, or clear it."}
              </td>
            </tr>
          ) : q.isError && !rows.length ? (
            <tr key="error">
              <td colSpan={span} className="empty">
                The hub did not answer: {q.error.message}.{" "}
                <button className="btn" type="button" onClick={() => void q.refetch()}>
                  Try again
                </button>
              </td>
            </tr>
          ) : q.isPending ? (
            <tr key="loading">
              <td colSpan={span} className="load">
                Loading…
              </td>
            </tr>
          ) : !rows.length ? (
            <tr key="empty">
              <td colSpan={span} className="empty">
                {p.empty}
              </td>
            </tr>
          ) : (
            items.map((it) => {
              const row = rows[it.index];
              if (row === undefined && endRow) {
                return (
                  <tr key="end" data-end aria-rowindex={it.index + 2} className="end">
                    <td colSpan={span}>{endRow}</td>
                  </tr>
                );
              }
              if (row === undefined) {
                return (
                  <tr key="more" data-index={it.index} aria-rowindex={it.index + 2}>
                    <td colSpan={span} className="load">
                      {q.isFetchNextPageError ? "The next page did not load." : "Loading more…"}
                    </td>
                  </tr>
                );
              }
              return (
                <tr
                  key={p.rowKey(row)}
                  data-row
                  data-index={it.index}
                  aria-rowindex={it.index + 2}
                  aria-current={it.index === cursor || undefined}
                  className={[p.rowHref ? "click go" : "click", p.rowClass?.(row)].filter(Boolean).join(" ")}
                  tabIndex={p.rowHref ? undefined : it.index === cursor || (cursor < 0 && it.index === 0) ? 0 : -1}
                  onClick={(e) => {
                    setCursor(it.index);
                    if (p.rowHref && opensRow(e)) {
                      void navigate(p.rowHref(row));
                    }
                  }}
                  onKeyDown={(e) => {
                    if (isMenuKey(e) && openRowMenu(e.currentTarget)) {
                      e.preventDefault();
                      setCursor(it.index);
                      menuKeyAt.current = e.timeStamp;
                    }
                  }}
                  onContextMenu={(e) => {
                    // The browser's own menu that follows the same key press, where it comes on keyup.
                    if (e.timeStamp - menuKeyAt.current < 1000) {
                      e.preventDefault();
                    }
                  }}
                >
                  {p.columns.map((c, i) => (
                    <td key={c.id} className={[c.align, c.className].filter(Boolean).join(" ") || undefined}>
                      {i === 0 && p.rowHref ? (
                        <Link className="cl" to={p.rowHref(row)} tabIndex={it.index === cursor || (cursor < 0 && it.index === 0) ? 0 : -1}>
                          {c.cell(row)}
                        </Link>
                      ) : (
                        c.cell(row)
                      )}
                    </td>
                  ))}
                </tr>
              );
            })
          )}
          {bottom > 0 && (
            <tr className="pad" aria-hidden="true">
              <td colSpan={span} style={{ height: bottom }} />
            </tr>
          )}
        </tbody>
      </table>
    </div>
  );
}

/** Shift F10 or the context-menu key: the keys that open a row's menu. */
function isMenuKey(e: KeyboardEvent): boolean {
  return !e.altKey && !e.ctrlKey && !e.metaKey && (e.key === "ContextMenu" || (e.shiftKey && e.key === "F10"));
}

function fixedRect(rect: { width: number; height: number }) {
  return {
    initialRect: rect,
    observeElementRect: (_: unknown, cb: (r: { width: number; height: number }) => void) => {
      cb(rect);
      return () => {};
    },
  };
}

// The header's name is its text alone, not its resize handle's name too.
function HeaderCell<T>({ column: c, sort, onSort, cols }: { column: Column<T>; sort: string; onSort(s: string): void; cols: ColumnWidths }) {
  if (!c.sort) {
    return (
      <th className={[c.align, c.className].filter(Boolean).join(" ") || undefined} title={c.head ? c.header : undefined} aria-label={c.header}>
        {c.head ?? c.header}
        <Resizer cols={cols} id={c.id} label={c.header} />
      </th>
    );
  }
  const dir = sort === c.sort ? "ascending" : sort === `-${c.sort}` ? "descending" : undefined;
  const next = dir === "ascending" ? `-${c.sort}` : c.sort;
  return (
    <th className={c.align} aria-sort={dir} aria-label={c.header}>
      <button type="button" onClick={() => onSort(next)} title={`Sort by ${c.header.toLowerCase()}`}>
        {c.header}
        {dir && (
          <span className="arr" aria-hidden="true">
            {dir === "ascending" ? "↑" : "↓"}
          </span>
        )}
      </button>
      <Resizer cols={cols} id={c.id} label={c.header} />
    </th>
  );
}
