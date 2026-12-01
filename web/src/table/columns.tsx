// Columns the viewer can widen or narrow, in every table of the interface:
// a handle on the right edge of each header cell, dragged with the pointer
// or moved with the arrow keys, double-clicked (or Enter) to go back to the
// default. Widths are kept per table in this browser (src/table/widths.ts).
//
// Cost: while a handle is dragged, only the <col> and the table's least
// width are written to the page, never a React render of the rows; the
// width is committed once, when the pointer is let go. A cell's full text is
// put in its title only when the pointer enters it and it is cut, so nothing
// is measured while the table draws.

import { useCallback, useLayoutEffect, useRef, useState, type CSSProperties, type MouseEvent, type ReactNode, type RefObject } from "react";

import { clampWidth, cssWidth, keyWidth, loadWidths, MAX_WIDTH, MIN_WIDTH, minTableWidth, saveWidths, storageKey, withWidth, type ColumnSpec, type Widths } from "./widths";

export interface ColumnWidths {
  columns: readonly ColumnSpec[];
  widths: Widths;
  /** For the table element: its ref, its least width, and the full text of a cut cell. */
  table: { ref: RefObject<HTMLTableElement | null>; style: CSSProperties | undefined; onMouseOver(e: MouseEvent<HTMLElement>): void };
  /** Sets a column's width and keeps it; null goes back to the default. */
  set(id: string, px: number | null): void;
  /** Shows a width while it is dragged, without a render; null shows the committed one again. */
  preview(id: string, px: number | null): void;
}

/**
 * The widths of a table's columns. name keys what is kept; without it the
 * column ids do, so that the same list in two places (a cluster's machines
 * and the fleet's) shares its widths only when it shows the same columns.
 */
export function useColumnWidths(columns: readonly ColumnSpec[], name?: string): ColumnWidths {
  const key = storageKey(columns, name);
  const [state, setState] = useState(() => ({ key, widths: loadWidths(key, columns) }));
  let { widths } = state;
  if (state.key !== key) {
    // Other columns: their own kept widths, read while rendering so that the
    // table is never drawn with the widths of another.
    widths = loadWidths(key, columns);
    setState({ key, widths });
  }
  const ref = useRef<HTMLTableElement>(null);

  const set = useCallback(
    (id: string, px: number | null) =>
      setState((s) => {
        const next = withWidth(s.widths, id, px);
        // Writing the same value twice (React may call this twice) is harmless.
        saveWidths(s.key, next);
        return { key: s.key, widths: next };
      }),
    [],
  );

  const preview = useCallback(
    (id: string, px: number | null) => {
      const table = ref.current;
      const c = columns.find((x) => x.id === id);
      if (!table || !c) {
        return;
      }
      const shown = px === null ? widths : withWidth(widths, id, px);
      for (const col of table.querySelectorAll<HTMLTableColElement>("col[data-col]")) {
        if (col.dataset.col === id) {
          col.style.width = cssWidth(c, shown) ?? "";
        }
      }
      table.style.minWidth = minTableWidth(columns, shown) ?? "";
    },
    [columns, widths],
  );

  const min = minTableWidth(columns, widths);
  return { columns, widths, table: { ref, style: min ? { minWidth: min } : undefined, onMouseOver: showFullText }, set, preview };
}

/** The table's columns, at the viewer's widths or their defaults. */
export function ColGroup({ cols }: { cols: ColumnWidths }) {
  return (
    <colgroup>
      {cols.columns.map((c) => {
        const w = cssWidth(c, cols.widths);
        return <col key={c.id} data-col={c.id} style={w ? { width: w } : undefined} />;
      })}
    </colgroup>
  );
}

/** A header cell of a table that is not a virtual list, with its resize handle. */
export function Th({ cols, id, label, className, children }: { cols: ColumnWidths; id: string; label: string; className?: string; children?: ReactNode }) {
  return (
    <th className={className} aria-label={label}>
      {children ?? label}
      <Resizer cols={cols} id={id} label={label} />
    </th>
  );
}

/**
 * The handle on the right edge of a header cell, a direct child of it. It is
 * a focusable separator whose value is the column's width in pixels: the
 * arrow keys change it (Shift for bigger steps), Home makes it the
 * narrowest, Enter and a double click give the default back.
 */
export function Resizer({ cols, id, label }: { cols: ColumnWidths; id: string; label: string }) {
  const ref = useRef<HTMLDivElement>(null);
  const drag = useRef<{ x: number; from: number; px: number } | null>(null);
  const own = cols.widths[id];
  const [on, setOn] = useState(false);

  const shown = () => widthOf(ref.current);
  const tell = (px: number) => ref.current?.setAttribute("aria-valuenow", String(px));

  // The value is the width on the screen: what the viewer set, or what the
  // default came to, read once the column is laid out.
  useLayoutEffect(() => {
    ref.current?.setAttribute("aria-valuenow", String(own ?? widthOf(ref.current)));
  }, [own]);

  const end = (commit: boolean) => {
    const d = drag.current;
    drag.current = null;
    setOn(false);
    if (!d) {
      return;
    }
    if (commit && d.px !== Math.round(d.from)) {
      cols.set(id, d.px);
    } else {
      cols.preview(id, null);
      tell(own ?? shown());
    }
  };

  return (
    <div
      ref={ref}
      className={on ? "rz on" : "rz"}
      role="separator"
      aria-orientation="vertical"
      aria-label={`Width of ${label}`}
      aria-valuemin={MIN_WIDTH}
      aria-valuemax={MAX_WIDTH}
      tabIndex={0}
      onFocus={() => tell(own ?? shown())}
      onKeyDown={(e) => {
        if (e.key === "Escape" && drag.current) {
          e.preventDefault();
          end(false);
          return;
        }
        const next = keyWidth(e.key, e.shiftKey, own ?? shown());
        if (next === null) {
          return;
        }
        // The list's own keys (Enter opens a row) do not see this one.
        e.preventDefault();
        e.stopPropagation();
        cols.set(id, next === "reset" ? null : next);
      }}
      onDoubleClick={(e) => {
        e.preventDefault();
        cols.set(id, null);
      }}
      onPointerDown={(e) => {
        if (e.button !== 0) {
          return;
        }
        // No text selection and no sort while dragging.
        e.preventDefault();
        e.stopPropagation();
        const from = ref.current?.parentElement?.getBoundingClientRect().width ?? 0;
        drag.current = { x: e.clientX, from, px: Math.round(from) };
        try {
          // The drag goes on when the pointer leaves the handle.
          ref.current?.setPointerCapture?.(e.pointerId);
        } catch {
          // A pointer the browser no longer knows: the drag works while over the handle.
        }
        setOn(true);
      }}
      onPointerMove={(e) => {
        const d = drag.current;
        if (!d) {
          return;
        }
        const px = clampWidth(d.from + e.clientX - d.x);
        if (px !== d.px) {
          d.px = px;
          cols.preview(id, px);
          tell(px);
        }
      }}
      onPointerUp={() => end(true)}
      onPointerCancel={() => end(false)}
      onClick={(e) => e.stopPropagation()}
    />
  );
}

/** The width of the header cell a handle sits in. */
function widthOf(handle: HTMLElement | null): number {
  return Math.round(handle?.parentElement?.getBoundingClientRect().width ?? 0);
}

/**
 * Puts a cell's full text in its title when the pointer enters it and the
 * text is cut, and takes it away when it is no longer cut. A cell whose own
 * code gave it, or something inside it, a title keeps that one.
 */
export function showFullText(e: MouseEvent<HTMLElement>) {
  const cell = e.target instanceof Element ? e.target.closest("td, th") : null;
  if (!(cell instanceof HTMLElement) || !e.currentTarget.contains(cell)) {
    return;
  }
  const ours = cell.dataset.tip !== undefined;
  if (!ours && (cell.hasAttribute("title") || cell.querySelector("[title]"))) {
    return;
  }
  const text = (cell.textContent ?? "").replace(/\s+/g, " ").trim();
  if (text && cell.scrollWidth > cell.clientWidth) {
    cell.title = text;
    cell.dataset.tip = "";
  } else if (ours) {
    cell.removeAttribute("title");
    delete cell.dataset.tip;
  }
}
