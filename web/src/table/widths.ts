// The widths of a table's columns: a default for each column, which the
// viewer may change by dragging or with the keyboard, remembered per table
// in this browser only. Nothing here touches the page; src/table/columns.tsx
// puts it on the screen.

/** The narrowest a column may be dragged: its padding and a few letters. */
export const MIN_WIDTH = 48;
/** The widest a column may be made. */
export const MAX_WIDTH = 1600;
/** What a column without a width keeps, at least, once another was resized. */
export const MIN_AUTO = 96;
/** One arrow key; with Shift, BIG_STEP. */
export const STEP = 10;
export const BIG_STEP = 50;

// Default widths that never cut what they show, in the font's own units, so
// that they hold on every system font: ch is the width of a digit of the
// table's font, and 24px the cell's padding.
/** A date: "2026-11-25". */
export const DATE_WIDTH = "calc(11ch + 24px)";
/** An instant: "2026-11-25 14:32 UTC". */
export const UTC_WIDTH = "calc(20ch + 24px)";
/** An instant and how long ago: "2026-11-25 14:32 UTC · 3d 12h". */
export const UTC_AGO_WIDTH = "calc(27ch + 24px)";
/** A short instant and how long ago: "11-25 14:32 · 3d 12h". */
export const SHORT_AGO_WIDTH = "calc(21ch + 24px)";

export interface ColumnSpec {
  id: string;
  /** A CSS width; a column without one takes what the others leave. */
  width?: string | undefined;
  /** For a column without a width: the least it keeps, so the table scrolls sideways before it is cut further. */
  min?: string | undefined;
}

/** Widths the viewer set, in pixels, by column id. */
export type Widths = Readonly<Record<string, number>>;

const PREFIX = "minosd.columns.";

/** The key a table's widths are kept under: its name, or its columns. */
export function storageKey(columns: readonly ColumnSpec[], name?: string): string {
  return PREFIX + (name ?? columns.map((c) => c.id).join(","));
}

export function clampWidth(px: number): number {
  return Math.round(Math.min(MAX_WIDTH, Math.max(MIN_WIDTH, px)));
}

/**
 * The widths kept for a table, for the columns it still has. Anything
 * unreadable is ignored: storage that throws, text that is not JSON, values
 * that are not numbers.
 */
export function loadWidths(key: string, columns: readonly ColumnSpec[], storage: () => Storage = () => localStorage): Widths {
  let text: string | null;
  try {
    text = storage().getItem(key);
  } catch {
    return {};
  }
  if (!text) {
    return {};
  }
  let v: unknown;
  try {
    v = JSON.parse(text);
  } catch {
    return {};
  }
  if (!v || typeof v !== "object" || Array.isArray(v)) {
    return {};
  }
  const out: Record<string, number> = {};
  for (const c of columns) {
    const px = (v as Record<string, unknown>)[c.id];
    if (typeof px === "number" && Number.isFinite(px)) {
      out[c.id] = clampWidth(px);
    }
  }
  return out;
}

/** Keeps a table's widths; none kept removes the key. Storage that throws keeps nothing. */
export function saveWidths(key: string, widths: Widths, storage: () => Storage = () => localStorage): void {
  try {
    if (Object.keys(widths).length) {
      storage().setItem(key, JSON.stringify(widths));
    } else {
      storage().removeItem(key);
    }
  } catch {
    // Blocked storage: the widths last until the page is left.
  }
}

/** The widths with one column set to px, or back to its default with null. */
export function withWidth(widths: Widths, id: string, px: number | null): Widths {
  const out: Record<string, number> = { ...widths };
  if (px === null) {
    delete out[id];
  } else {
    out[id] = clampWidth(px);
  }
  return out;
}

/** A column's CSS width: the viewer's, else its default. */
export function cssWidth(c: ColumnSpec, widths: Widths): string | undefined {
  const px = widths[c.id];
  return px === undefined ? c.width : `${px}px`;
}

/**
 * The least width of the table once the viewer has set a width, as CSS: the
 * sum of the fixed columns and MIN_AUTO for each column without a width, so
 * that a wider column makes the table scroll sideways instead of squeezing
 * the others to nothing. Columns in percent follow the table and are left
 * out. A column with no width of its own counts its least width, so that
 * it is never squeezed to nothing; a width in percent counts nothing.
 */
export function minTableWidth(columns: readonly ColumnSpec[], widths: Widths): string | undefined {
  // At the default widths too: without a least width a column with no width of its own is
  // squeezed to nothing by the others on a narrow screen, and its values cannot be read.
  const parts = columns.flatMap((c) => {
    const w = cssWidth(c, widths);
    if (w === undefined) {
      return [c.min ?? `${MIN_AUTO}px`];
    }
    return w.trim().endsWith("%") ? [] : [w];
  });
  return parts.length ? `calc(${parts.join(" + ")})` : undefined;
}

/**
 * What a key does on a column's resize handle, from the width it has now:
 * a new width, "reset" to the default, or null when the key is not one of
 * the handle's.
 */
export function keyWidth(key: string, shift: boolean, now: number): number | "reset" | null {
  const step = shift ? BIG_STEP : STEP;
  switch (key) {
    case "ArrowRight":
      return clampWidth(now + step);
    case "ArrowLeft":
      return clampWidth(now - step);
    case "Home":
      return MIN_WIDTH;
    case "Enter":
      return "reset";
    default:
      return null;
  }
}
