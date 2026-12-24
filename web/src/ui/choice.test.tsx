import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { useState } from "react";
import { afterEach, describe, expect, it, vi } from "vitest";

import { choose, chosenOf, offered } from "../test/choice";
import { Choice, type Option } from "./Choice";

const sizes: Option[] = ["Small", "Medium", "Large"].map((l) => ({ value: l.toLowerCase(), label: l }));
const many: Option[] = Array.from({ length: 250 }, (_, i) => ({ value: `m-${i}`, label: `worker-${i}`, ...(i > 1 && { group: "Workers" }) }));

function Held({ options, start, said }: { options: Option[]; start: string; said?: (v: string) => void }) {
  const [v, setV] = useState(start);
  return (
    <>
      <label htmlFor="c">Size</label>
      <Choice
        id="c"
        value={v}
        options={options}
        onChange={(x) => {
          setV(x);
          said?.(x);
        }}
      />
    </>
  );
}
const box = () => screen.getByLabelText("Size");
const active = () => document.getElementById(document.querySelector('[role="combobox"][aria-activedescendant]')?.getAttribute("aria-activedescendant") ?? "")?.textContent;
const key = (k: string, on: Element = box()) => fireEvent.keyDown(on, { key: k });

afterEach(cleanup);

describe("the one menu", () => {
  it("is chosen from by the mouse, and says a choice once", () => {
    const said = vi.fn();
    render(<Held options={sizes} start="small" said={said} />);
    expect(offered(box())).toEqual(["Small", "Medium", "Large"]);
    choose(box(), "Large");
    expect(chosenOf(box())).toBe("Large");
    expect(box().getAttribute("aria-expanded")).toBe("false");
    choose(box(), "Large");
    expect(said.mock.calls).toEqual([["large"]]);
  });

  it("opens on what is chosen; the arrows, Home and End move, Enter takes and Esc leaves it", () => {
    const outside = vi.fn();
    render(
      <div onKeyDown={outside}>
        <Held options={sizes} start="medium" />
      </div>,
    );
    key("ArrowDown");
    expect(active()).toBe("Medium");
    key("ArrowDown");
    key("ArrowDown");
    expect(active()).toBe("Large");
    key("Home");
    expect(active()).toBe("Small");
    key("Escape");
    expect(chosenOf(box())).toBe("Medium");
    expect(screen.queryByRole("option", { hidden: true })).toBeNull();
    // A form or a dialog around it does not hear the Esc that closed it.
    expect(outside).not.toHaveBeenCalled();
    key("Enter");
    key("End");
    key("Enter");
    expect(chosenOf(box())).toBe("Large");
  });

  it("finds an option by its first letters, and the letters are no shortcut of the page", () => {
    const outside = vi.fn();
    render(
      <div onKeyDown={outside}>
        <Held options={sizes} start="small" />
      </div>,
    );
    key("l");
    expect(active()).toBe("Large");
    key("Enter");
    expect(chosenOf(box())).toBe("Large");
    expect(outside).not.toHaveBeenCalled();
  });

  it("has a search in a long list, and draws a part of it", () => {
    render(<Held options={many} start="m-0" />);
    fireEvent.click(box());
    expect(screen.getAllByRole("option", { hidden: true })).toHaveLength(100);
    expect(screen.getByText("150 more. Search to find them.")).toBeTruthy();
    const search = screen.getByLabelText("Search");
    fireEvent.change(search, { target: { value: "worker-24" } });
    expect(screen.getAllByRole("option", { hidden: true }).map((o) => o.textContent)).toEqual(["worker-24", ...Array.from({ length: 10 }, (_, i) => `worker-${240 + i}`)]);
    key("ArrowDown", search);
    key("Enter", search);
    expect(chosenOf(box())).toBe("worker-240");
    fireEvent.click(box());
    fireEvent.change(screen.getByLabelText("Search"), { target: { value: "nothing" } });
    expect(screen.getByText("No results")).toBeTruthy();
  });
});
