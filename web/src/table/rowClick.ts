// A click anywhere on a row opens the row's object, as its name's link
// does. The link stays the way for the keyboard, a middle click and "open
// in a new tab"; the row only adds a target for the mouse. A click that
// lands on something of the row's own (a link, a button, a field), that
// ends a selection of the row's text, or that carries a modifier key is
// left to the browser.

import type { MouseEvent } from "react";

/** What inside a row acts on a click by itself. */
const OWN = "a, button, input, select, textarea, label, summary, [role='button'], [contenteditable='true']";

/** Whether a click on a row (its currentTarget) should open the row's object. */
export function opensRow(e: MouseEvent<HTMLElement>): boolean {
  if (e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) {
    return false;
  }
  const row = e.currentTarget;
  const hit = e.target instanceof Element ? e.target.closest(OWN) : null;
  if (hit && row.contains(hit)) {
    return false;
  }
  const sel = window.getSelection();
  if (sel && !sel.isCollapsed && sel.toString().trim() && (row.contains(sel.anchorNode) || row.contains(sel.focusNode))) {
    return false;
  }
  return true;
}

/**
 * Opens the ⋮ menu of a list's row (src/ui/menu.tsx), if it has one, and puts the focus on its
 * first item. Returns whether there was a menu to open.
 */
export function openRowMenu(row: HTMLElement): boolean {
  const button = row.querySelector<HTMLButtonElement>("button.kebab");
  const menu = button?.nextElementSibling;
  if (!button || !(menu instanceof HTMLElement)) {
    return false;
  }
  if (!isOpen(menu)) {
    button.click();
  }
  menu.querySelector<HTMLElement>(":scope > a, :scope > button")?.focus();
  return true;
}

function isOpen(menu: HTMLElement): boolean {
  try {
    return menu.matches(":popover-open");
  } catch {
    // A browser (or jsdom) without popovers.
    return false;
  }
}
