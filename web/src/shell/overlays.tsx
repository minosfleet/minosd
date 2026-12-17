// The command palette and the keys dialog. They load on first use.

import { useQuery } from "@tanstack/react-query";
import { useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import { Autocomplete, Dialog, Heading, Input, Menu, MenuItem, Modal, ModalOverlay, SearchField, type Key } from "react-aria-components";
import { useNavigate } from "react-router";

import { getListClustersQueryOptions, getListMachinesQueryOptions } from "../api/gen/minosd";
import { parseChangeFilter, parseMachineFilter } from "../lib/filters";
import { parseClusterFilter } from "../lib/query";
import { Icon, type IconName } from "./icons";
import { leave } from "./keys";
import { keyList } from "./keylist";
import { screens } from "./screens";
import { effectiveTheme, setTheme } from "./theme";

interface Item {
  id: string;
  label: string;
  hint: string;
  icon: IconName;
  run(): void;
}

const clusterName = /^[a-z0-9]([-a-z0-9]*[a-z0-9])?$/;
const hostname = /^[a-z0-9]([-a-z0-9.]*[a-z0-9])?$/;
/** How long typing pauses before the palette asks the hub for a cluster. */
const LOOKUP_DELAY = 150;

/**
 * Search and commands. Clusters and machines are found through the API: a
 * cluster when its whole name is typed, a machine by its whole host name or a
 * part of it. A filter of the clusters, machines or changes list
 * can be opened from here.
 */
export function Palette(p: { onClose(): void; onKeys(): void; typed?(): string; onReady?(): void }) {
  const { onClose, onKeys, onReady, typed } = p;
  const navigate = useNavigate();
  const [text, setText] = useState("");
  // What was typed since Ctrl K is taken over when the palette is shown, not
  // when it renders: React may render it well before it shows it, while the
  // shell goes on collecting keys. The field takes the keyboard in the same
  // step, so that no key falls between the two.
  const field = useRef<HTMLInputElement>(null);
  useLayoutEffect(() => {
    field.current?.focus();
    const early = typed?.() ?? "";
    if (early) {
      // eslint-disable-next-line react-hooks/set-state-in-effect -- the keys are the shell's until this moment, and the palette must not paint without them
      setText((t) => early + t);
    }
    onReady?.();
  }, [typed, onReady]);
  const q = text.trim().toLowerCase();

  // The hub is asked once typing pauses, not on every keystroke.
  const [asked, setAsked] = useState(q);
  useEffect(() => {
    const t = setTimeout(() => setAsked(q), LOOKUP_DELAY);
    return () => clearTimeout(t);
  }, [q]);
  const lookup = clusterName.test(q);
  const found = useQuery({ ...getListClustersQueryOptions({ name: [asked], pageSize: 1 }), enabled: lookup && asked === q });
  const lookupHost = hostname.test(q);
  const machines = useQuery({ ...getListMachinesQueryOptions({ hostname: [asked], pageSize: 5 }), enabled: lookupHost && asked === q });
  // A machine is also found by a part of its host name: the name a person
  // knows is often the host name without its prefix.
  const partly = useQuery({ ...getListMachinesQueryOptions({ q: asked, sort: "hostname", pageSize: 20 }), enabled: lookupHost && asked === q });

  const items = useMemo(() => {
    const go = (path: string) => () => {
      onClose();
      leave(path, (p) => void navigate(p));
    };
    const out: Item[] = [];
    if (lookup && asked === q) {
      for (const c of found.data?.items ?? []) {
        out.push({ id: `cluster:${c.id}`, label: c.name, hint: "cluster", icon: "layers", run: go(`/clusters/${c.id}`) });
      }
    }
    if (lookupHost && asked === q) {
      // The machines of that exact host name first, then those whose host
      // name holds what was typed, the shortest first; five in all.
      const seen = new Set<string>();
      const named = [...(machines.data?.items ?? []), ...(partly.data?.items ?? []).filter((m) => m.hostname.includes(q)).sort((a, b) => a.hostname.length - b.hostname.length)];
      for (const m of named) {
        if (seen.size < 5 && !seen.has(m.id)) {
          seen.add(m.id);
          out.push({ id: `machine:${m.id}`, label: m.hostname, hint: "machine", icon: "server", run: go(`/machines/${m.id}`) });
        }
      }
    }
    const theme = effectiveTheme() === "dark" ? "light" : "dark";
    const commands: Item[] = [
      ...screens.map((s) => ({ id: `go:${s.path}`, label: `Go to ${s.title}`, hint: `g ${s.key}`, icon: s.icon, run: go(s.path) })),
      { id: "theme", label: `Switch to the ${theme} theme`, hint: "theme", icon: theme === "dark" ? "moon" : "sun", run: () => { setTheme(theme); onClose(); } },
      { id: "theme-system", label: "Follow the system theme", hint: "theme", icon: "settings-2", run: () => { setTheme(null); onClose(); } },
      { id: "keys", label: "Show the keyboard shortcuts", hint: "?", icon: "keyboard", run: () => { onClose(); onKeys(); } },
    ];
    out.push(...commands.filter((c) => !q || c.label.toLowerCase().includes(q)));
    const enc = encodeURIComponent(q);
    if (q && parseClusterFilter(q).params) {
      out.push({ id: "filter", label: `Clusters matching ${q}`, hint: "filter", icon: "search", run: go(`/clusters?q=${enc}`) });
    }
    if (q && parseMachineFilter(q).params) {
      out.push({ id: "filter-m", label: `Machines matching ${q}`, hint: "filter", icon: "search", run: go(`/machines?q=${enc}`) });
    }
    if (q.includes(":") && parseChangeFilter(q).params) {
      out.push({ id: "filter-c", label: `Changes matching ${q}`, hint: "filter", icon: "search", run: go(`/changes?q=${enc}`) });
    }
    return out;
  }, [q, asked, lookup, lookupHost, found.data, machines.data, partly.data, navigate, onClose, onKeys]);

  // While the hub is asked, the results wait, so that a result that arrives
  // does not land above the one the keyboard has chosen. Enter pressed
  // meanwhile opens the first result once they are in.
  const pending = (lookup || lookupHost) && (asked !== q || found.isFetching || machines.isFetching || partly.isFetching);
  const shown = useMemo(() => (pending ? [] : items), [pending, items]);
  // The text an Enter pressed while the hub was asked was meant for: the
  // first result of that text is opened once it is in; a new text drops it.
  const enterWaits = useRef<string | undefined>(undefined);
  useEffect(() => {
    if (enterWaits.current !== undefined && !pending) {
      const meant = enterWaits.current;
      enterWaits.current = undefined;
      if (meant === q) {
        shown[0]?.run();
      }
    }
  }, [pending, shown, q]);

  const run = (key: Key) => shown.find((i) => i.id === key)?.run();
  // The field's key handler may be kept from an earlier render.
  const latest = useRef({ shown, pending, q });
  useLayoutEffect(() => {
    latest.current = { shown, pending, q };
  });

  return (
    <ModalOverlay className="overlay" isOpen isDismissable onOpenChange={(open) => !open && onClose()}>
      <Modal className="modal pal">
        <Dialog aria-label="Search and commands">
          <Autocomplete inputValue={text} onInputChange={setText}>
            <SearchField aria-label="Search clusters, machines and commands" autoFocus className="in">
              <Icon name="search" />
              <Input
                ref={field}
                placeholder="A cluster or machine name, a filter, or a command"
                spellCheck={false}
                onKeyDown={(e) => {
                  if (e.key !== "Enter") {
                    return;
                  }
                  // While the hub is asked no row is shown, whatever the list
                  // last marked as active: Enter is the palette's, and opens
                  // the first result of this text once it is in. Otherwise,
                  // with no result chosen, Enter opens the first one.
                  if (latest.current.pending) {
                    e.preventDefault();
                    enterWaits.current = latest.current.q;
                  } else if (!e.currentTarget.getAttribute("aria-activedescendant")) {
                    e.preventDefault();
                    latest.current.shown[0]?.run();
                  }
                }}
              />
            </SearchField>
            {/* A new top result takes the focus, so that Enter always opens the
                first row shown: the text taken over from the shell and a result
                that arrives after typing paused both change the list without a
                key. */}
            <Menu
              key={shown[0]?.id ?? ""}
              className="list"
              items={shown}
              onAction={run}
              aria-label="Results"
              autoFocus="first"
              renderEmptyState={() => <div className="sec">{pending ? "Searching…" : "Nothing matches."}</div>}
            >
              {(item) => (
                <MenuItem id={item.id} textValue={item.label} className="opt">
                  <Icon name={item.icon} />
                  <span>{item.label}</span>
                  <small>{item.hint}</small>
                </MenuItem>
              )}
            </Menu>
          </Autocomplete>
          <div className="foot" aria-hidden="true">
            <span>
              <kbd>↑</kbd> <kbd>↓</kbd> move
            </span>
            <span>
              <kbd>Enter</kbd> open
            </span>
            <span>
              <kbd>Esc</kbd> {text ? "clear" : "close"}
            </span>
          </div>
        </Dialog>
      </Modal>
    </ModalOverlay>
  );
}

export function KeysDialog({ onClose }: { onClose(): void }) {
  return (
    <ModalOverlay className="overlay" isOpen isDismissable onOpenChange={(open) => !open && onClose()}>
      <Modal className="modal keys">
        <Dialog>
          <Heading slot="title">Keyboard</Heading>
          <dl>
            {keyList.map(([k, what]) => (
              <div key={k}>
                <dt>
                  <kbd>{k}</kbd>
                </dt>
                <dd>{what}</dd>
              </div>
            ))}
          </dl>
        </Dialog>
      </Modal>
    </ModalOverlay>
  );
}
