// The filter field of a list, kept in the address: the field follows the
// address, and typing updates the address a moment later, a quick filter at
// once. What the field holds is parsed into the API's parameters by the
// screen; the server filters.

import { useCallback, useEffect, useMemo, useState, type ReactNode } from "react";
import { useSearchParams } from "react-router";

import type { Parsed } from "../lib/filters";
import { count } from "../lib/format";
import { Icon } from "../shell/icons";

export { NoMatch } from "./bits";

/** The text of the filter in the address parameter `name`, and the field that edits it. */
export function useUrlFilter(name = "q") {
  const [search, setSearch] = useSearchParams();
  const q = search.get(name) ?? "";
  const [text, setText] = useState(q);
  const [shownQ, setShownQ] = useState(q);
  if (q !== shownQ) {
    setShownQ(q);
    if (q !== text.trim()) {
      setText(q);
    }
  }
  const apply = useCallback(
    (value: string) =>
      setSearch(
        (s) => {
          const n = new URLSearchParams(s);
          if (value.trim()) {
            n.set(name, value.trim());
          } else {
            n.delete(name);
          }
          return n;
        },
        { replace: true },
      ),
    [setSearch, name],
  );
  useEffect(() => {
    if (text.trim() === q) {
      return;
    }
    const t = setTimeout(() => apply(text), 250);
    return () => clearTimeout(t);
  }, [text, q, apply]);
  return { q, text, setText, apply };
}

/** One address parameter as a value, and a setter that keeps the others. */
export function useUrlParam(name: string, fallback = ""): [string, (value: string, replace?: boolean) => void] {
  const [search, setSearch] = useSearchParams();
  const value = search.get(name) ?? fallback;
  const set = useCallback(
    (v: string, replace = false) =>
      setSearch(
        (s) => {
          const n = new URLSearchParams(s);
          if (v && v !== fallback) {
            n.set(name, v);
          } else {
            n.delete(name);
          }
          return n;
        },
        { replace },
      ),
    [setSearch, name, fallback],
  );
  return [value, set];
}

export interface Chip {
  label: string;
  q: string;
}

/** The bar above a list: the filter field, quick filters, and how many rows are loaded. */
export function FilterBar(p: {
  label: string;
  placeholder: string;
  filter: ReturnType<typeof useUrlFilter>;
  error: string | undefined;
  chips?: Chip[];
  loaded: { n: number; more: boolean } | null;
  children?: ReactNode;
}) {
  const { filter: f } = p;
  const id = `ferr-${p.label.replace(/\W+/g, "-").toLowerCase()}`;
  return (
    <>
      <div className="bar">
        <div className="fld">
          <Icon name="search" />
          <input
            className="filter"
            data-filter
            value={f.text}
            onChange={(e) => f.setText(e.target.value)}
            placeholder={p.placeholder}
            aria-label={p.label}
            aria-invalid={p.error ? true : undefined}
            aria-describedby={id}
            spellCheck={false}
            autoComplete="off"
          />
        </div>
        {p.chips && (
          <div className="seg" role="group" aria-label="Quick filters">
            {p.chips.map((c) => (
              <button
                key={c.label}
                type="button"
                className="chip"
                aria-pressed={f.q === c.q}
                onClick={() => {
                  f.setText(c.q);
                  f.apply(c.q);
                }}
              >
                {c.label}
              </button>
            ))}
          </div>
        )}
        {p.children}
        <span className="sp" />
        <span className="cnt" aria-live="polite">
          {/* No count under a filter that is not valid: the rows are not its own. */}
          {p.loaded && !p.error ? (
            <>
              <b>{count(p.loaded.n)}</b>
              {p.loaded.more ? "+ loaded" : " shown"}
            </>
          ) : null}
        </span>
      </div>
      <div className="ferr" id={id} role="status">
        {p.error ?? ""}
      </div>
    </>
  );
}

/** A filter field whose text is parsed into the API's parameters: the server filters. */
export function useParsedFilter<P extends object>(parse: (text: string) => Parsed<P>) {
  const filter = useUrlFilter();
  const parsed = parse(filter.q);
  const typed = parse(filter.text);
  const key = JSON.stringify(parsed.params ?? {});
  const params = useMemo(() => JSON.parse(key) as P, [key]);
  return { filter, params, error: typed.error ?? parsed.error, enabled: !parsed.error };
}
