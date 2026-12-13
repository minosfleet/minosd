// The ⋮ menu of a row or a page (ADR 0088). Its own module: the clusters
// list needs it without the cards of ui/parts.tsx, and a shared chunk holds
// a whole module.

import { useId, useRef, type KeyboardEvent } from "react";
import { Link } from "react-router";

import { Icon } from "../shell/icons";

export interface MenuItem {
  label: string;
  /** A link, or an action. */
  to?: string;
  onSelect?: () => void;
  danger?: boolean;
  /** A line above the item, where the menu turns to another kind of action. */
  sep?: boolean;
  /** Why the caller cannot do it: the item is shown greyed, with this reason under it. */
  why?: string;
}

/** The keys that open the menu of the chosen row of a list (src/table/VirtualTable.tsx), as aria-keyshortcuts names them. */
export const ROW_MENU_KEYS = "Shift+F10 ContextMenu";

/**
 * The ⋮ menu of a row or a page: a popover in the top layer, closed by Esc,
 * a click outside, or choosing an item. Inside it the arrows, j and k move
 * between the items, so that they do not move the list beneath. A menu of a
 * list's row (row) also opens from the keyboard on its row, by Shift F10 or
 * the context-menu key.
 */
export function RowMenu({ label, items, row = false }: { label: string; items: MenuItem[]; row?: boolean }) {
  const id = useId();
  const pop = useRef<HTMLDivElement>(null);
  const close = () => pop.current?.hidePopover?.();
  const onKey = (e: KeyboardEvent<HTMLDivElement>) => {
    const step = { ArrowDown: 1, j: 1, ArrowUp: -1, k: -1 }[e.key];
    if (!step || e.altKey || e.ctrlKey || e.metaKey) {
      return;
    }
    e.preventDefault();
    const all = [...(pop.current?.querySelectorAll<HTMLElement>(":scope > a, :scope > button") ?? [])];
    const at = all.indexOf(document.activeElement as HTMLElement);
    all[(at + step + all.length) % all.length]?.focus();
  };
  return (
    <>
      <button type="button" className="kebab" popoverTarget={id} aria-label={label} title={label} aria-keyshortcuts={row ? ROW_MENU_KEYS : undefined}>
        <Icon name="ellipsis-vertical" />
      </button>
      <div id={id} className="menu" popover="auto" ref={pop} onKeyDown={onKey}>
        {items.map((it) => [
          it.sep && <hr key={`${it.label}-sep`} />,
          it.why ? (
            <button key={it.label} type="button" className="why" disabled aria-description={it.why}>
              {it.label}
              <span className="fhint">{it.why}</span>
            </button>
          ) : it.to ? (
            <Link key={it.label} to={it.to} className={it.danger ? "danger" : undefined} onClick={close}>
              {it.label}
            </Link>
          ) : (
            <button
              key={it.label}
              type="button"
              className={it.danger ? "danger" : undefined}
              onClick={() => {
                close();
                it.onSelect?.();
              }}
            >
              {it.label}
            </button>
          ),
        ])}
      </div>
    </>
  );
}
