// The menu of every choice of the console: one value of a list. The ARIA
// pattern is the APG's select-only combobox, and in a long list its editable
// one: the focus stays on the button, or on the search field, and
// aria-activedescendant names the option. The list is a popover: the browser
// draws it over everything, a modal dialog included, closes it by Esc and by
// a click outside, and gives the focus back (as ui/menu.tsx does).

import { useId, useRef, useState, type KeyboardEvent } from "react";

import { Icon } from "../shell/icons";

export interface Option {
  value: string;
  label: string;
  /** A line under the label. */
  note?: string;
  /** The heading it stands under, with the options of the same heading beside it. */
  group?: string;
}

/** A list longer than this has a search field. */
const LONG = 9;
/** How many options of a list are drawn: the search finds the others. */
const DRAWN = 100;
/** How long the letters typed one after another make one word. */
const WORD_MS = 700;

export function Choice(p: {
  value: string;
  options: Option[];
  onChange(value: string): void;
  /** The id of a <label>'s target; aria-label where no label stands beside it. */
  id?: string;
  "aria-label"?: string;
  /** Words before the value, inside the button: a filter's name. */
  prefix?: string;
  /** Shown while no option has the value. */
  placeholder?: string;
  disabled?: boolean;
  autoFocus?: boolean;
}) {
  const own = useId();
  const button = useRef<HTMLButtonElement>(null);
  const pop = useRef<HTMLDivElement>(null);
  const word = useRef({ text: "", at: 0 });
  const [open, setOpen] = useState(false);
  const [q, setQ] = useState("");
  const [at, setAt] = useState(0);

  const long = p.options.length > LONG;
  const found = q ? p.options.filter((o) => `${o.label} ${o.note ?? ""}`.toLowerCase().includes(q.toLowerCase())) : p.options;
  const shown = found.slice(0, DRAWN);
  const chosen = p.options.find((o) => o.value === p.value);
  const optionId = (i: number) => `${own}-o${i}`;
  const active = open && shown[at] ? optionId(at) : undefined;

  const move = (i: number) => {
    setAt(i);
    document.getElementById(optionId(i))?.scrollIntoView?.({ block: "nearest" });
  };
  // jsdom has no popover: the state alone opens it there.
  const show = (i = Math.max(0, p.options.findIndex((o) => o.value === p.value))) => {
    setQ("");
    setAt(i < DRAWN ? i : 0);
    pop.current?.showPopover?.();
    setOpen(true);
  };
  const hide = () => {
    pop.current?.hidePopover?.();
    setOpen(false);
  };
  const take = (o: Option | undefined) => {
    hide();
    button.current?.focus();
    if (o && o.value !== p.value) {
      p.onChange(o.value);
    }
  };
  /** The option the letters typed so far begin, from the active one on; a letter typed again goes to the next. */
  const typed = (key: string, now: number): number => {
    const w = word.current;
    w.text = now - w.at < WORD_MS ? w.text + key.toLowerCase() : key.toLowerCase();
    w.at = now;
    const same = [...w.text].every((c) => c === w.text[0]);
    const text = same ? w.text.slice(0, 1) : w.text;
    const from = open ? at : p.options.findIndex((o) => o.value === p.value);
    for (let i = 0; i < shown.length; i++) {
      const n = (from + (same ? 1 : 0) + i + shown.length) % shown.length;
      if (shown[n]?.label.toLowerCase().startsWith(text)) {
        return n;
      }
    }
    return -1;
  };

  const onKey = (e: KeyboardEvent<HTMLElement>) => {
    if (e.altKey || e.ctrlKey || e.metaKey) {
      return;
    }
    const done = () => {
      e.preventDefault();
      e.stopPropagation();
    };
    if (!open) {
      if (["ArrowDown", "ArrowUp", "Enter", " "].includes(e.key)) {
        done();
        show();
      } else if (e.key.length === 1) {
        done();
        const n = long ? -1 : typed(e.key, e.timeStamp);
        show(n < 0 ? undefined : n);
      }
      return;
    }
    const last = shown.length - 1;
    const search = e.target instanceof HTMLInputElement;
    if (e.key === "ArrowDown" || e.key === "ArrowUp") {
      done();
      move(Math.min(last, Math.max(0, at + (e.key === "ArrowDown" ? 1 : -1))));
    } else if (!search && (e.key === "Home" || e.key === "End")) {
      done();
      move(e.key === "Home" ? 0 : last);
    } else if (e.key === "Enter" || (e.key === " " && !search)) {
      done();
      take(shown[at]);
    } else if (e.key === "Tab") {
      take(shown[at]);
    } else if (e.key === "Escape") {
      // The dialog and the form around it do not hear it.
      done();
      hide();
      button.current?.focus();
    } else if (e.key.length === 1) {
      // A letter is the list's, never a shortcut of the page.
      e.stopPropagation();
      if (!search) {
        e.preventDefault();
        const n = typed(e.key, e.timeStamp);
        if (n >= 0) {
          move(n);
        }
      }
    }
  };

  return (
    <span className="dd" onKeyDown={onKey}>
      <button
        ref={button}
        id={p.id}
        type="button"
        className="ddb"
        role="combobox"
        aria-haspopup="listbox"
        aria-expanded={open}
        aria-controls={`${own}-l`}
        aria-activedescendant={long ? undefined : active}
        aria-label={p["aria-label"]}
        value={p.value}
        disabled={p.disabled}
        autoFocus={p.autoFocus}
        onPointerDown={(e) => {
          // Pressed while open, the browser would close the list, and the click after it would open it again.
          if (open) {
            e.preventDefault();
            e.currentTarget.dataset.shut = "";
          }
        }}
        onClick={(e) => {
          const shut = "shut" in e.currentTarget.dataset;
          delete e.currentTarget.dataset.shut;
          if (open || shut) {
            hide();
          } else {
            show();
          }
        }}
      >
        <span className="v">
          {p.prefix && <span className="pre">{p.prefix} </span>}
          {chosen?.label ?? <span className="pre">{p.placeholder ?? "Select"}</span>}
        </span>
        <Icon name="chevron-down" />
      </button>
      <div ref={pop} className="ddm" popover="auto" onToggle={(e) => setOpen(e.newState === "open")}>
        {open && long && (
          <input
            className="filter plain"
            role="combobox"
            aria-label="Search"
            aria-expanded="true"
            aria-controls={`${own}-l`}
            aria-activedescendant={active}
            placeholder="Search"
            autoComplete="off"
            spellCheck={false}
            autoFocus
            value={q}
            onChange={(e) => {
              setQ(e.target.value);
              setAt(0);
            }}
          />
        )}
        <div className="ddl" role="listbox" id={`${own}-l`} aria-label="Options" tabIndex={-1}>
          {open &&
            shown.map((o, i) => [
              o.group && o.group !== shown[i - 1]?.group && (
                <p key={`g-${o.group}`} className="ddg" role="presentation">
                  {o.group}
                </p>
              ),
              <div
                key={o.value}
                id={optionId(i)}
                role="option"
                aria-selected={o.value === p.value}
                className={i === at ? "ddo at" : "ddo"}
                onPointerMove={() => i !== at && setAt(i)}
                onMouseDown={(e) => e.preventDefault()}
                onClick={() => take(o)}
              >
                <Icon name="tick" />
                <span>
                  {o.label}
                  {o.note && <small>{o.note}</small>}
                </span>
              </div>,
            ])}
          {open && shown.length === 0 && <p className="ddg">No results</p>}
          {open && found.length > shown.length && <p className="ddg">{found.length - shown.length} more. Search to find them.</p>}
        </div>
      </div>
    </span>
  );
}
