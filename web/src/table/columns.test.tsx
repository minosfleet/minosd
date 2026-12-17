import { act, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { ColGroup, Th, useColumnWidths } from "./columns";
import { MIN_AUTO, MIN_WIDTH, STEP } from "./widths";

const COLUMNS = [{ id: "name", width: "150px" }, { id: "added", width: "100px" }, { id: "rest" }];
const KEY = "minosd.columns.test";

function Table({ onEnter }: { onEnter?: () => void }) {
  const cols = useColumnWidths(COLUMNS, "test");
  return (
    <div onKeyDown={(e) => e.key === "Enter" && onEnter?.()}>
      <table className="t" {...cols.table} aria-label="T">
        <ColGroup cols={cols} />
        <thead>
          <tr>
            <Th cols={cols} id="name" label="Name" />
            <Th cols={cols} id="added" label="Added" />
            <Th cols={cols} id="rest" label="Rest" />
          </tr>
        </thead>
        <tbody>
          <tr>
            <td>a-long-cluster-name</td>
            <td>
              <span title="2026-11-25 10:00 UTC">2026-11-25</span>
            </td>
            <td>labels</td>
          </tr>
        </tbody>
      </table>
    </div>
  );
}

const handle = (name: string) => screen.getByRole("separator", { name: `Width of ${name}` });
const col = (id: string) => document.querySelector<HTMLTableColElement>(`col[data-col="${id}"]`);
const table = () => screen.getByRole("table", { name: "T" });

/** Header cells are this wide on the "screen" (jsdom has no layout). */
function headerWidth(px: number) {
  vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (this: HTMLElement) {
    const w = this.tagName === "TH" ? px : 0;
    return { width: w, height: 30, x: 0, y: 0, top: 0, left: 0, right: w, bottom: 30, toJSON: () => ({}) } as DOMRect;
  });
}

beforeEach(() => localStorage.clear());
afterEach(() => localStorage.clear());

describe("resizable columns", () => {
  it("starts at the defaults, with a focusable separator on every header that says the width", () => {
    headerWidth(150);
    render(<Table />);
    expect(col("name")?.style.width).toBe("150px");
    expect(col("rest")?.style.width).toBe("");
    expect(table().style.minWidth).toBe(`calc(${150 + 100 + MIN_AUTO}px)`);
    for (const name of ["Name", "Added", "Rest"]) {
      const h = handle(name);
      expect(h.tabIndex).toBe(0);
      expect(h.getAttribute("aria-orientation")).toBe("vertical");
      expect(h.getAttribute("aria-valuenow")).toBe("150");
      expect(h.getAttribute("aria-valuemin")).toBe(String(MIN_WIDTH));
    }
    // The header's name is its text, not its handle's too.
    expect(screen.getByRole("columnheader", { name: "Added" })).toBeTruthy();
  });

  it("widens and narrows with the arrow keys, keeps the width, and goes back with Enter", () => {
    headerWidth(100);
    const onEnter = vi.fn();
    const view = render(<Table onEnter={onEnter} />);
    const h = handle("Added");
    fireEvent.keyDown(h, { key: "ArrowRight" });
    fireEvent.keyDown(h, { key: "ArrowRight" });
    expect(col("added")?.style.width).toBe(`${100 + 2 * STEP}px`);
    expect(h.getAttribute("aria-valuenow")).toBe(String(100 + 2 * STEP));
    expect(JSON.parse(localStorage.getItem(KEY) ?? "{}")).toEqual({ added: 100 + 2 * STEP });
    // The table makes room: the fixed columns and the least width of the free one.
    expect(table().style.minWidth).toBe(`calc(${150 + 100 + 2 * STEP + MIN_AUTO}px)`);
    fireEvent.keyDown(h, { key: "ArrowLeft", shiftKey: true });
    expect(col("added")?.style.width).toBe(`${100 + 2 * STEP - 50}px`);

    // Kept for the next visit of the same table.
    view.unmount();
    render(<Table onEnter={onEnter} />);
    expect(col("added")?.style.width).toBe(`${100 + 2 * STEP - 50}px`);

    // Enter gives the default back, and the list behind does not see the key.
    fireEvent.keyDown(handle("Added"), { key: "Enter" });
    expect(col("added")?.style.width).toBe("100px");
    expect(localStorage.getItem(KEY)).toBeNull();
    expect(table().style.minWidth).toBe(`calc(${150 + 100 + MIN_AUTO}px)`);
    expect(onEnter).not.toHaveBeenCalled();
  });

  it("follows a drag without a render and keeps the width once let go", () => {
    headerWidth(100);
    render(<Table />);
    const h = handle("Added");
    fireEvent.pointerDown(h, { button: 0, clientX: 500, pointerId: 1 });
    fireEvent.pointerMove(h, { clientX: 580, pointerId: 1 });
    expect(col("added")?.style.width).toBe("180px");
    expect(table().style.minWidth).toBe(`calc(${150 + 180 + MIN_AUTO}px)`);
    expect(h.getAttribute("aria-valuenow")).toBe("180");
    expect(localStorage.getItem(KEY)).toBeNull();
    fireEvent.pointerMove(h, { clientX: 640, pointerId: 1 });
    fireEvent.pointerUp(h, { clientX: 640, pointerId: 1 });
    expect(col("added")?.style.width).toBe("240px");
    expect(JSON.parse(localStorage.getItem(KEY) ?? "{}")).toEqual({ added: 240 });
  });

  it("never drags a column narrower than the least width", () => {
    headerWidth(100);
    render(<Table />);
    const h = handle("Name");
    fireEvent.pointerDown(h, { button: 0, clientX: 500, pointerId: 1 });
    fireEvent.pointerMove(h, { clientX: 0, pointerId: 1 });
    fireEvent.pointerUp(h, { clientX: 0, pointerId: 1 });
    expect(col("name")?.style.width).toBe(`${MIN_WIDTH}px`);
  });

  it("puts the column back when a drag is cancelled, and keeps nothing for a click", () => {
    headerWidth(100);
    render(<Table />);
    const h = handle("Added");
    fireEvent.pointerDown(h, { button: 0, clientX: 500, pointerId: 1 });
    fireEvent.pointerMove(h, { clientX: 700, pointerId: 1 });
    fireEvent.pointerCancel(h, { pointerId: 1 });
    expect(col("added")?.style.width).toBe("100px");
    expect(table().style.minWidth).toBe(`calc(${150 + 100 + MIN_AUTO}px)`);
    fireEvent.pointerDown(h, { button: 0, clientX: 500, pointerId: 1 });
    fireEvent.pointerUp(h, { clientX: 500, pointerId: 1 });
    expect(localStorage.getItem(KEY)).toBeNull();
  });

  it("goes back to the default on a double click", () => {
    localStorage.setItem(KEY, JSON.stringify({ name: 400 }));
    render(<Table />);
    expect(col("name")?.style.width).toBe("400px");
    fireEvent.doubleClick(handle("Name"));
    expect(col("name")?.style.width).toBe("150px");
    expect(localStorage.getItem(KEY)).toBeNull();
  });

  it("works when storage throws: the width changes for this page and nothing fails", () => {
    headerWidth(100);
    vi.spyOn(Storage.prototype, "getItem").mockImplementation(() => {
      throw new DOMException("blocked", "SecurityError");
    });
    vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => {
      throw new DOMException("blocked", "SecurityError");
    });
    render(<Table />);
    fireEvent.keyDown(handle("Name"), { key: "ArrowRight" });
    // From the width on the screen, as the arrow keys always start.
    expect(col("name")?.style.width).toBe(`${100 + STEP}px`);
  });

  it("shows a cell's full text in a tooltip only while it is cut, and keeps a title of the cell's own", () => {
    render(<Table />);
    const cell = screen.getByText("a-long-cluster-name");
    let cut = true;
    Object.defineProperty(cell, "clientWidth", { configurable: true, get: () => 60 });
    Object.defineProperty(cell, "scrollWidth", { configurable: true, get: () => (cut ? 140 : 60) });
    act(() => void fireEvent.mouseOver(cell));
    expect(cell.title).toBe("a-long-cluster-name");
    cut = false;
    act(() => void fireEvent.mouseOver(cell));
    expect(cell.hasAttribute("title")).toBe(false);

    const date = screen.getByText("2026-11-25").closest("td");
    if (!date) {
      throw new Error("no date cell");
    }
    Object.defineProperty(date, "clientWidth", { configurable: true, get: () => 60 });
    Object.defineProperty(date, "scrollWidth", { configurable: true, get: () => 140 });
    fireEvent.mouseOver(date);
    expect(date.hasAttribute("title")).toBe(false);
  });
});
