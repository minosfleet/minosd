// A person's way through the console's one menu (ui/Choice.tsx), for tests.

import { fireEvent, within } from "@testing-library/react";

// jsdom draws no popover: what is in one counts as hidden there.
const optionsOf = (box: HTMLElement) => within(document.getElementById(box.getAttribute("aria-controls") ?? "") as HTMLElement).getAllByRole("option", { hidden: true });

/** The labels a menu offers, read by opening it and closing it again. */
export function offered(box: HTMLElement): string[] {
  fireEvent.click(box);
  const labels = optionsOf(box).map((o) => o.querySelector("span")?.firstChild?.textContent ?? "");
  fireEvent.keyDown(box, { key: "Escape" });
  return labels;
}

/** Opens the menu and takes the option of a label. */
export function choose(box: HTMLElement, label: string | RegExp): void {
  fireEvent.click(box);
  const o = optionsOf(box).find((x) => (typeof label === "string" ? x.textContent === label : label.test(x.textContent ?? "")));
  if (!o) {
    throw new Error(`the menu offers no ${String(label)}: ${optionsOf(box).map((x) => x.textContent).join(", ")}`);
  }
  fireEvent.click(o);
}

/** What a menu shows as chosen. */
export const chosenOf = (box: HTMLElement): string => box.querySelector(".v")?.textContent ?? "";
