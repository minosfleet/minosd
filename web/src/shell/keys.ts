// The keyboard layer: one handler on the document for the whole interface.
//
//   Ctrl K, Cmd K, :   search and commands
//   /                  focus the filter of this screen
//   g then a letter    jump to a screen (see screens.ts)
//   j, k, arrows       next and previous row of the screen's list
//   Enter              open the row
//   1 … 9              the tabs of this screen, [ and ] the previous and next
//   ?                  the keys
//   Esc                leave the filter, close a dialog
//
// Every handler here is attached in a layout effect, in the same commit that
// draws what it acts on: a key pressed as soon as a screen is seen reaches
// its handler. A passive effect runs after the paint, and a key that comes
// between the two is lost (the browser tests press keys that soon, and lost
// some under load).

import { createContext, useContext, useLayoutEffect, useRef, useState } from "react";

import { screens } from "./screens";

/** What the list of the current screen does with the row keys. */
export interface ListKeys {
  move(delta: number): void;
  open(): void;
}

/** The tabs of the current screen: the addresses they open, in order. */
export interface TabKeys {
  paths: string[];
  /** The tab shown now, from 0. */
  current: number;
}

export interface KeysApi {
  /** The list that j, k and Enter act on; null when the screen has none. */
  setList(list: ListKeys | null): void;
  /** The tabs that the digits and [ ] act on; null when the screen has none. */
  setTabs?(tabs: TabKeys | null): void;
  openPalette(): void;
  openKeys(): void;
}

export const KeysContext = createContext<KeysApi>({ setList() {}, setTabs() {}, openPalette() {}, openKeys() {} });

/** Makes the digits and [ ] switch between these tabs while they are shown. */
export function useTabKeys(paths: string[], current: number): void {
  const { setTabs } = useContext(KeysContext);
  const key = paths.join("\n");
  useLayoutEffect(() => {
    setTabs?.({ paths: key.split("\n"), current });
    return () => setTabs?.(null);
  }, [setTabs, key, current]);
}

/** Makes a list the one that the row keys act on while it is shown. */
export function useListKeys(list: ListKeys, enabled = true): void {
  const { setList } = useContext(KeysContext);
  const latest = useRef(list);
  useLayoutEffect(() => {
    latest.current = list;
  });
  useLayoutEffect(() => {
    if (!enabled) {
      return;
    }
    setList({ move: (d) => latest.current.move(d), open: () => latest.current.open() });
    return () => setList(null);
  }, [setList, enabled]);
}

const typing = "input, textarea, select, [contenteditable=''], [contenteditable='true']";
const control = "a, button, [role='button'], [role='link']";

export interface GlobalKeys {
  navigate(path: string): void;
  openPalette(): void;
  openKeys(): void;
  list(): ListKeys | null;
  tabs?(): TabKeys | null;
  /** A dialog is open: it has the keyboard. */
  blocked: boolean;
}

/** Installs the document handler; returns whether a "g" waits for its letter. */
export function useGlobalKeys(k: GlobalKeys): boolean {
  const [pending, setPending] = useState(false);
  const latest = useRef(k);
  const pendingRef = useRef(false);
  useLayoutEffect(() => {
    latest.current = k;
  });

  useLayoutEffect(() => {
    let timer: ReturnType<typeof setTimeout> | undefined;
    const wait = (on: boolean) => {
      pendingRef.current = on;
      setPending(on);
      if (timer) {
        clearTimeout(timer);
        timer = undefined;
      }
      if (on) {
        timer = setTimeout(() => wait(false), 1500);
      }
    };

    const onKey = (e: KeyboardEvent) => {
      const k = latest.current;
      if (e.defaultPrevented || e.isComposing) {
        return;
      }
      // A dialog of a screen has the keyboard while it is open.
      if (document.querySelector("dialog[open]")) {
        return;
      }
      const mod = e.ctrlKey || e.metaKey;
      if (mod && !e.altKey && e.key.toLowerCase() === "k") {
        e.preventDefault();
        k.openPalette();
        return;
      }
      if (k.blocked || mod || e.altKey) {
        return;
      }
      const target = e.target instanceof Element ? e.target : null;
      if (target?.closest(typing)) {
        if (e.key === "Escape" && target instanceof HTMLElement) {
          target.blur();
        }
        return;
      }
      if (pendingRef.current) {
        wait(false);
        const screen = screens.find((s) => s.key === e.key);
        if (screen) {
          e.preventDefault();
          k.navigate(screen.path);
        }
        return;
      }
      const list = k.list();
      const tabs = k.tabs?.();
      if (tabs && /^[1-9]$/.test(e.key)) {
        const path = tabs.paths[Number(e.key) - 1];
        if (path !== undefined) {
          e.preventDefault();
          k.navigate(path);
        }
        return;
      }
      if (tabs && (e.key === "[" || e.key === "]")) {
        const path = tabs.paths[tabs.current + (e.key === "]" ? 1 : -1)];
        if (path !== undefined) {
          e.preventDefault();
          k.navigate(path);
        }
        return;
      }
      switch (e.key) {
        case "g":
          e.preventDefault();
          wait(true);
          return;
        case "/": {
          const filter = document.querySelector<HTMLElement>("[data-filter]");
          if (filter) {
            e.preventDefault();
            filter.focus();
          }
          return;
        }
        case "?":
          e.preventDefault();
          k.openKeys();
          return;
        case ":":
          e.preventDefault();
          k.openPalette();
          return;
        case "j":
        case "ArrowDown":
          if (list) {
            e.preventDefault();
            list.move(1);
          }
          return;
        case "k":
        case "ArrowUp":
          if (list) {
            e.preventDefault();
            list.move(-1);
          }
          return;
        case "Enter":
          // On a link or a button, Enter is theirs.
          if (list && !target?.closest(control)) {
            e.preventDefault();
            list.open();
          }
          return;
      }
    };
    document.addEventListener("keydown", onKey);
    return () => {
      document.removeEventListener("keydown", onKey);
      if (timer) {
        clearTimeout(timer);
      }
    };
  }, []);

  return pending;
}

/**
 * A key of one screen (n, d, Shift Delete), heard on the document as the
 * console's own keys are: not while typing, not while a dialog is open, not
 * with Ctrl, Cmd or Alt.
 */
export function useScreenKey(key: string, fn: () => void, opts: { shift?: boolean; enabled?: boolean } = {}) {
  const latest = useRef(fn);
  useLayoutEffect(() => {
    latest.current = fn;
  });
  const shift = opts.shift ?? false;
  const enabled = opts.enabled ?? true;
  useLayoutEffect(() => {
    if (!enabled) {
      return;
    }
    const on = (e: globalThis.KeyboardEvent) => {
      if (e.defaultPrevented || e.altKey || e.ctrlKey || e.metaKey || e.shiftKey !== shift || e.key.toLowerCase() !== key.toLowerCase()) {
        return;
      }
      if (document.querySelector("dialog[open]")) {
        return;
      }
      const t = e.target instanceof Element ? e.target : null;
      if (t?.closest("input, textarea, select, [contenteditable]")) {
        return;
      }
      e.preventDefault();
      latest.current();
    };
    document.addEventListener("keydown", on);
    return () => document.removeEventListener("keydown", on);
  }, [key, shift, enabled]);
}

/**
 * What a screen with unsaved work does when the console is about to leave it
 * by a key or the palette: it returns true when it took the leave over (it
 * asks first). One screen at a time; links are its own to catch.
 */
let leaveGuard: ((path: string) => boolean) | null = null;

/** Leaves for path unless the screen shown has taken the leave over. */
export function leave(path: string, go: (path: string) => void): void {
  if (leaveGuard?.(path)) {
    return;
  }
  go(path);
}

/** Holds the leave of the console while fn is given. */
export function useLeaveGuard(fn: ((path: string) => boolean) | null): void {
  const latest = useRef(fn);
  useLayoutEffect(() => {
    latest.current = fn;
  });
  const on = fn !== null;
  useLayoutEffect(() => {
    if (!on) {
      return;
    }
    const guard = (path: string) => latest.current?.(path) ?? false;
    leaveGuard = guard;
    return () => {
      if (leaveGuard === guard) {
        leaveGuard = null;
      }
    };
  }, [on]);
}
