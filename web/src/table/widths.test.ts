import { describe, expect, it } from "vitest";

import {
  BIG_STEP,
  clampWidth,
  cssWidth,
  keyWidth,
  loadWidths,
  MAX_WIDTH,
  MIN_AUTO,
  MIN_WIDTH,
  minTableWidth,
  saveWidths,
  STEP,
  storageKey,
  withWidth,
} from "./widths";

const columns = [{ id: "name", width: "150px" }, { id: "share", width: "18%" }, { id: "added", width: "calc(11ch + 24px)" }, { id: "labels" }];

/** A storage in memory, as the browser's would be. */
function memory(): Storage {
  const m = new Map<string, string>();
  return {
    get length() {
      return m.size;
    },
    clear: () => m.clear(),
    getItem: (k) => m.get(k) ?? null,
    key: (i) => [...m.keys()][i] ?? null,
    removeItem: (k) => void m.delete(k),
    setItem: (k, v) => void m.set(k, String(v)),
  };
}

function throwing(): Storage {
  throw new DOMException("blocked", "SecurityError");
}

describe("column widths", () => {
  it("keeps a width between the narrowest and the widest, in whole pixels", () => {
    expect(clampWidth(0)).toBe(MIN_WIDTH);
    expect(clampWidth(-500)).toBe(MIN_WIDTH);
    expect(clampWidth(100000)).toBe(MAX_WIDTH);
    expect(clampWidth(150.6)).toBe(151);
  });

  it("keys a table by its name, or else by its columns", () => {
    expect(storageKey(columns, "overview.attention")).toBe("minosd.columns.overview.attention");
    expect(storageKey(columns)).toBe("minosd.columns.name,share,added,labels");
    expect(storageKey(columns.slice(1))).not.toBe(storageKey(columns));
  });

  it("gives back what it kept, for the columns the table still has", () => {
    const s = memory();
    saveWidths("k", { name: 220, gone: 300 }, () => s);
    expect(loadWidths("k", columns, () => s)).toEqual({ name: 220 });
  });

  it("forgets the key when no width is set", () => {
    const s = memory();
    saveWidths("k", { name: 220 }, () => s);
    saveWidths("k", {}, () => s);
    expect(s.getItem("k")).toBeNull();
  });

  it("ignores what it cannot read, and keeps clamping what it can", () => {
    const s = memory();
    for (const text of ["not json", "[1,2]", "null", '"220"', '{"name":"220"}', '{"name":null}']) {
      s.setItem("k", text);
      expect(loadWidths("k", columns, () => s), text).toEqual({});
    }
    s.setItem("k", '{"name":5,"added":99999}');
    expect(loadWidths("k", columns, () => s)).toEqual({ name: MIN_WIDTH, added: MAX_WIDTH });
  });

  it("works when storage throws: nothing is read and nothing fails", () => {
    expect(loadWidths("k", columns, throwing)).toEqual({});
    expect(() => saveWidths("k", { name: 200 }, throwing)).not.toThrow();
    const full = memory();
    full.setItem = () => {
      throw new DOMException("full", "QuotaExceededError");
    };
    expect(() => saveWidths("k", { name: 200 }, () => full)).not.toThrow();
  });

  it("sets one column and gives another its default back", () => {
    const w = withWidth({ name: 200 }, "added", 30);
    expect(w).toEqual({ name: 200, added: MIN_WIDTH });
    expect(withWidth(w, "name", null)).toEqual({ added: MIN_WIDTH });
  });

  it("puts the viewer's width over the default", () => {
    expect(cssWidth(columns[0]!, {})).toBe("150px");
    expect(cssWidth(columns[0]!, { name: 210 })).toBe("210px");
    expect(cssWidth(columns[3]!, {})).toBeUndefined();
  });

  it("leaves the table as it was until a width is set, then makes room for every column", () => {
    expect(minTableWidth(columns, {})).toBe("calc(150px + calc(11ch + 24px) + 96px)");
    // The column in percent follows the table; the one without a width keeps MIN_AUTO.
    expect(minTableWidth(columns, { name: 400 })).toBe(`calc(400px + calc(11ch + 24px) + ${MIN_AUTO}px)`);
    expect(minTableWidth(columns, { labels: 500 })).toBe("calc(150px + calc(11ch + 24px) + 500px)");
  });

  it("keeps a column's own least width from the start, so the table scrolls sideways before that column is cut", () => {
    const kept = columns.map((c) => (c.width === undefined ? { ...c, min: "220px" } : c));
    expect(minTableWidth(kept, {})).toBe("calc(150px + calc(11ch + 24px) + 220px)");
  });

  it("moves with the arrow keys, further with Shift, to the narrowest with Home, and back with Enter", () => {
    expect(keyWidth("ArrowRight", false, 100)).toBe(100 + STEP);
    expect(keyWidth("ArrowLeft", false, 100)).toBe(100 - STEP);
    expect(keyWidth("ArrowRight", true, 100)).toBe(100 + BIG_STEP);
    expect(keyWidth("ArrowLeft", true, 60)).toBe(MIN_WIDTH);
    expect(keyWidth("ArrowRight", true, MAX_WIDTH)).toBe(MAX_WIDTH);
    expect(keyWidth("Home", false, 300)).toBe(MIN_WIDTH);
    expect(keyWidth("Enter", false, 300)).toBe("reset");
    expect(keyWidth("j", false, 300)).toBeNull();
    expect(keyWidth("ArrowDown", false, 300)).toBeNull();
  });
});
