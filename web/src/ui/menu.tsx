// The ⋮ menu of a row or a page (ADR 0088). Its own module: the clusters
// list needs it without the cards of ui/parts.tsx, and a shared chunk holds
// a whole module.

import { useId, useRef } from "react";
import { Link } from "react-router";

import { Icon } from "../shell/icons";

export interface MenuItem {
  label: string;
  /** A link, or an action. */
  to?: string;
  onSelect?: () => void;
  danger?: boolean;
}

/**
 * The ⋮ menu of a row or a page: a popover in the top layer, closed by Esc,
 * a click outside, or choosing an item.
 */
export function RowMenu({ label, items }: { label: string; items: MenuItem[] }) {
  const id = useId();
  const pop = useRef<HTMLDivElement>(null);
  const close = () => pop.current?.hidePopover?.();
  return (
    <>
      <button type="button" className="kebab" popoverTarget={id} aria-label={label} title={label}>
        <Icon name="ellipsis-vertical" />
      </button>
      <div id={id} className="menu" popover="auto" ref={pop}>
        {items.map((it) =>
          it.to ? (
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
        )}
      </div>
    </>
  );
}
