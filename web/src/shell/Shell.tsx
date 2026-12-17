// The frame of every screen (ADR 0088): the dark top bar (the logo, the
// scope, the search that opens the command palette, the event stream, the
// theme, who is signed in), the left navigation (the fleet's sections, or a
// cluster's tree with its context card), and the keyboard layer.

import { useQuery, useQueryClient } from "@tanstack/react-query";
import { lazy, Suspense, useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { Link, NavLink, useLocation, useNavigate } from "react-router";

import { getGetClusterQueryOptions, getGetHubQueryOptions, getGetMachineQueryOptions, getGetNotificationReadMarkQueryOptions } from "../api/gen/minosd";
import type { Caller, Cluster, IntentNodeCounts } from "../api/gen/minosd.schemas";
import { useLiveUpdates, type LiveState } from "../api/live";
import { ScreenBoundary } from "./boundary";
import { healthTone, lastKnown, viewState } from "../lib/tone";
import { useNow } from "../lib/useNow";
import { StateBadge } from "../ui/page";
import { clusterTree } from "./clusterTree";
import { Icon } from "./icons";
import { KeysContext, leave, useGlobalKeys, type KeysApi, type ListKeys, type TabKeys } from "./keys";
import { Logo } from "./logo";
import { Running } from "./running";
import { screenOf, screens } from "./screens";
import { WhoAmI } from "./session";
import { effectiveTheme, setTheme, THEME_EVENT } from "./theme";

// The palette and the keys dialog load when first opened: they are not part
// of what any screen needs to show. So does the list of the scope's menu.
const Palette = lazy(() => import("./overlays").then((m) => ({ default: m.Palette })));
const KeysDialog = lazy(() => import("./overlays").then((m) => ({ default: m.KeysDialog })));
const ScopeList = lazy(() => import("./scope"));
const BellList = lazy(() => import("./bell"));

/** The cluster an address is about: its own pages, or a machine's, through the machine. */
function useScopeCluster(pathname: string): { id?: string; rest?: string; cluster?: Cluster; machine: boolean } {
  const cm = /^\/clusters\/([^/]+)(\/.*)?$/.exec(pathname);
  const mm = cm ? null : /^\/machines\/([^/]+)/.exec(pathname);
  const machine = useQuery({ ...getGetMachineQueryOptions(mm?.[1] ?? ""), enabled: Boolean(mm) });
  const id = cm ? cm[1] : mm ? machine.data?.clusterId : undefined;
  const cluster = useQuery({ ...getGetClusterQueryOptions(id ?? ""), enabled: Boolean(id) });
  return { id, rest: cm ? (cm[2] ?? "") : undefined, cluster: cluster.data, machine: Boolean(mm) };
}

export function Shell({ children, me }: { children: ReactNode; me?: Caller }) {
  const location = useLocation();
  const navigate = useNavigate();
  const live = useLiveUpdates(useQueryClient());
  const [palette, setPalette] = useState(false);
  const [keys, setKeys] = useState(false);
  const list = useRef<ListKeys | null>(null);
  const tabs = useRef<TabKeys | null>(null);
  const scope = useScopeCluster(location.pathname);

  const api = useMemo<KeysApi>(
    () => ({
      setList: (l) => {
        list.current = l;
      },
      setTabs: (t) => {
        tabs.current = t;
      },
      openPalette: () => setPalette(true),
      openKeys: () => setKeys(true),
    }),
    [],
  );
  const pending = useGlobalKeys({
    navigate: (path) => leave(path, (p) => void navigate(p)),
    openPalette: api.openPalette,
    openKeys: api.openKeys,
    list: () => list.current,
    tabs: () => tabs.current,
    blocked: palette || keys,
  });

  const screen = screenOf(location.pathname);
  // A cluster's pages name themselves and the cluster (ClusterFrame).
  const clusterPage = /^\/clusters\/[^/]+/.test(location.pathname);
  useEffect(() => {
    if (!clusterPage) {
      document.title = screen ? `${screen.title} · minosd` : "minosd";
    }
  }, [screen, clusterPage]);

  // The palette's code is fetched when the browser is idle, so that the
  // first Ctrl K opens it at once.
  useEffect(() => {
    const preload = () => void import("./overlays");
    if ("requestIdleCallback" in window) {
      const id = window.requestIdleCallback(preload, { timeout: 5000 });
      return () => window.cancelIdleCallback(id);
    }
    const t = setTimeout(preload, 2000);
    return () => clearTimeout(t);
  }, []);

  // What is typed between Ctrl K and the moment the palette is shown is kept
  // and handed to it, so that no keystroke is lost while its code loads or
  // while React holds it back. A key kept here goes nowhere else, not into a
  // filter that had the focus; a key on the palette itself is its own. The
  // keys are emptied when the palette takes them and when it closes: the
  // palette may take them before this effect runs again.
  const early = useRef("");
  const [ready, setReady] = useState(false);
  // A layout effect, as the keys' own handler (keys.ts): attached in the
  // commit that opens the palette, before the next key can arrive.
  useLayoutEffect(() => {
    if (!palette || ready) {
      return;
    }
    const keep = (e: KeyboardEvent) => {
      if (e.target instanceof Element && e.target.closest(".pal")) {
        return;
      }
      if (e.key.length === 1 && !e.ctrlKey && !e.metaKey && !e.altKey && !e.isComposing) {
        e.preventDefault();
        early.current += e.key;
      }
    };
    document.addEventListener("keydown", keep);
    return () => document.removeEventListener("keydown", keep);
  }, [palette, ready]);
  const onReady = useCallback(() => setReady(true), []);
  const typedEarly = useCallback(() => {
    const typed = early.current;
    early.current = "";
    return typed;
  }, []);

  const closePalette = useCallback(() => {
    early.current = "";
    setPalette(false);
    setReady(false);
  }, []);
  const closeKeys = useCallback(() => setKeys(false), []);

  return (
    <KeysContext.Provider value={api}>
      <div className="app">
        <header className="top">
          <Link className="brand" to="/" aria-label="minosd, the fleet overview">
            <Logo />
          </Link>
          <Scope cluster={Boolean(scope.id || scope.machine)} name={scope.cluster?.name} id={scope.id} />
          <button className="gsearch" type="button" onClick={api.openPalette} aria-keyshortcuts="Control+K Meta+K">
            <Icon name="search" />
            <span>Search clusters, machines and commands</span>
            <kbd>Ctrl K</kbd>
          </button>
          <span className="spacer" />
          <Running />
          <Bell />
          <Live state={live} />
          <button className="tbtn keysbtn" type="button" onClick={api.openKeys} aria-label="Keys" title="Keys (?)" aria-keyshortcuts="?">
            <Icon name="keyboard" />
          </button>
          <ThemeButton />
          {me && (
            <>
              <span className="vline" />
              <WhoAmI me={me} />
            </>
          )}
        </header>
        <aside className="nav">
          {scope.id || scope.machine ? (
            <ClusterNav id={scope.id} rest={scope.rest} c={scope.cluster} />
          ) : (
            <FleetNav />
          )}
        </aside>
        <main id="main">
          {/* While a screen's code loads the shell stays; a screen that fails says so, and another address starts afresh. */}
          <ScreenBoundary at={location.pathname}>
            <Suspense fallback={null}>{children}</Suspense>
          </ScreenBoundary>
        </main>
      </div>
      {pending && (
        <div className="hint" role="status">
          g …
        </div>
      )}
      <Suspense fallback={null}>
        {palette && <Palette onClose={closePalette} onKeys={api.openKeys} typed={typedEarly} onReady={onReady} />}
        {keys && <KeysDialog onClose={closeKeys} />}
      </Suspense>
    </KeysContext.Provider>
  );
}

/** The scope: the whole fleet or one cluster, switched from a menu of clusters. */
function Scope({ cluster, id, name }: { cluster: boolean; id?: string; name?: string }) {
  const [open, setOpen] = useState(false);
  const pop = useRef<HTMLDivElement>(null);
  const close = useCallback(() => pop.current?.hidePopover?.(), []);
  return (
    <>
      <button type="button" className="tbtn scope" popoverTarget="scope-menu" title="Change the scope">
        <Icon name="layers" />
        <span className="lbl">{cluster ? "Cluster" : "Scope"}</span>
        <b>{cluster ? (name ?? "\u00a0") : "All clusters"}</b>
        <Icon name="chevron-down" className="i caret" />
      </button>
      <div id="scope-menu" className="menu scope-menu" popover="auto" ref={pop} onToggle={(e) => setOpen((e.nativeEvent as ToggleEvent).newState === "open")}>
        {open && (
          <Suspense fallback={null}>
            <ScopeList current={id} onPick={close} />
          </Suspense>
        )}
      </div>
    </>
  );
}

/**
 * The bell: how many notifications of the clusters the caller may read are
 * newer than the caller's read mark, and their list in a menu. The count
 * keeps its place when it is empty, so that nothing moves when it arrives.
 */
function Bell() {
  const mark = useQuery({ ...getGetNotificationReadMarkQueryOptions(), retry: false });
  const [open, setOpen] = useState(false);
  const pop = useRef<HTMLDivElement>(null);
  const close = useCallback(() => pop.current?.hidePopover?.(), []);
  const n = mark.data?.unread ?? 0;
  return (
    <>
      <button
        type="button"
        className="tbtn bell"
        popoverTarget="bell-menu"
        aria-label={n > 0 ? `Notifications, ${n} unread` : "Notifications"}
        title="Notifications"
      >
        <Icon name="bell" />
        <span className="cnt" data-zero={n === 0 ? "" : undefined} aria-hidden="true">
          {n > 99 ? "99+" : n}
        </span>
      </button>
      <div id="bell-menu" className="menu bell-menu" popover="auto" ref={pop} onToggle={(e) => setOpen((e.nativeEvent as ToggleEvent).newState === "open")}>
        {open && (
          <Suspense fallback={null}>
            <BellList onPick={close} />
          </Suspense>
        )}
      </div>
    </>
  );
}

function FleetNav() {
  return (
    <nav aria-label="Sections">
      <h2 className="sect">Fleet</h2>
      {screens.map((s) => (
        <NavLink key={s.path} className="item" to={s.path} end={s.path === "/"} title={`Press g, then ${s.key}`}>
          <Icon name={s.icon} />
          <span>{s.title}</span>
        </NavLink>
      ))}
      <Foot />
    </nav>
  );
}

/** The machines the Configuration page leads with: those that differ, lack a path, cannot take one, or are not in a whole form. */
function apart(c: IntentNodeCounts | undefined): number {
  return c ? c.differs + c.absent + c.invalid + c.notImported : 0;
}

/** A cluster's tree: the way back, the context card, its pages in the order of the digits. */
function ClusterNav({ id, rest, c }: { id?: string; rest?: string; c?: Cluster }) {
  const now = useNow();
  const o = c?.observed;
  const known = c && o ? lastKnown(viewState(c.attachment), c.attachment.lastSeenAt, now) : undefined;
  const items = clusterTree(c?.attachment.mode === "manage");
  const base = `/clusters/${id ?? ""}`;
  return (
    <nav aria-label="Cluster sections">
      <Link className="back" to="/clusters">
        <Icon name="chevron-left" />
        All clusters
      </Link>
      <div className="ctx">
        <b>{c?.name ?? " "}</b>
        <div className="meta">
          {c && (
            <>
              <StateBadge tone={o ? healthTone(o.health) : "off"} word={o?.health ?? c.attachment.state} known={known} />
              <span>{c.attachment.mode === "manage" ? "Manage" : "Observe"}</span>
              {o && <span>{o.machines.total === 1 ? "1 machine" : `${o.machines.total} machines`}</span>}
            </>
          )}
        </div>
      </div>
      {/* Drawn once the cluster is read, so that the pages do not move when its mode decides whether apply requests are among them. */}
      {id &&
        c &&
        items.map((it, i) => {
          const here = rest === undefined ? it.slug === "/machines" : it.holds(rest);
          return (
            <Link
              key={it.slug}
              className={it.child ? "item child" : "item"}
              to={base + it.slug}
              aria-current={here ? "page" : undefined}
              aria-keyshortcuts={i < 9 ? String(i + 1) : undefined}
              title={i < 9 ? `Press ${i + 1}` : undefined}
            >
              {!it.child && <Icon name={it.icon} />}
              <span>{it.title}</span>
              {it.slug === "/machines" && o && (
                <span className={o.machines.ready < o.machines.total ? "n att" : "n"} title="Ready of all">
                  {o.machines.ready}/{o.machines.total}
                </span>
              )}
              {it.slug === "/intent" && apart(o?.intent) > 0 && (
                <span className="n att" title="Machines that differ from the configuration, lack part of it, cannot take it, or are not in it">
                  {apart(o?.intent)}
                </span>
              )}
            </Link>
          );
        })}
      <Foot />
    </nav>
  );
}

function Foot() {
  // The hub's version is read again when the tab is looked at again: a hub upgraded under an open
  // page serves a newer console than the one loaded here, and the page says so.
  const hub = useQuery({ ...getGetHubQueryOptions(), staleTime: Infinity, retry: false, refetchOnWindowFocus: "always" });
  const version = hub.data?.version;
  const [first, setFirst] = useState<string | undefined>(undefined);
  if (version && !first) {
    setFirst(version);
  }
  const upgraded = Boolean(version && first && version !== first);
  return (
    <div className="foot">
      <span className="mono">{window.location.host}</span>
      <br />
      API v1alpha1
      <br />
      {/* Drawn empty before the version arrives, so that nothing below or above it moves. */}
      <span className="mono" data-testid="hub-version">{version ? `hub ${version}` : "\u00a0"}</span>
      {upgraded && (
        <>
          <br />
          <button type="button" className="lk" onClick={() => window.location.reload()}>
            The hub was upgraded: reload this page
          </button>
        </>
      )}
    </div>
  );
}

const liveWords: Record<LiveState, string> = { connecting: "connecting", live: "live", offline: "offline" };

function Live({ state }: { state: LiveState }) {
  return (
    <span className="live" data-state={state} title="One event stream for this tab">
      <span className="pulse" aria-hidden="true" />
      <span role="status">{liveWords[state]}</span>
    </span>
  );
}

function ThemeButton() {
  const [, redraw] = useState(0);
  useEffect(() => {
    const on = () => redraw((n) => n + 1);
    window.addEventListener(THEME_EVENT, on);
    return () => window.removeEventListener(THEME_EVENT, on);
  }, []);
  const next = effectiveTheme() === "dark" ? "light" : "dark";
  return (
    <button
      className="tbtn ibtn"
      type="button"
      aria-label={`Switch to the ${next} theme`}
      title={`Switch to the ${next} theme`}
      onClick={() => setTheme(next)}
    >
      <Icon name="moon" className="i moon" />
      <Icon name="sun" className="i sun" />
    </button>
  );
}
