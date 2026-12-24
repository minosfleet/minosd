// The clusters list: every attached cluster, sorted, filtered and paged by
// the server. The filter and the sort are kept in the address. Clusters are
// added and removed here, through the wizards (src/wizards/, loaded when one
// is first opened); a click anywhere on a row opens its cluster. More
// columns are offered under Columns. Styles in styles/fleet.css.

import { useQuery, useQueryClient } from "@tanstack/react-query";
import { lazy, Suspense, useCallback, useEffect, useMemo, useRef, useState, useSyncExternalStore } from "react";
import { Link, useSearchParams } from "react-router";

import { getListClustersQueryKey, listClusters } from "../api/gen/minosd";
import { ClusterSort, type Cluster } from "../api/gen/minosd.schemas";
import { count, plural, utc } from "../lib/format";
import { useScreenKey } from "../shell/keys";
import { meQuery } from "../shell/session";
import { canAttach, canOperate, ROLE_WHY } from "../lib/roles";
import { Gated } from "../ui/gated";
import { parseClusterFilter, type ClusterFilter } from "../lib/query";
import { useNow } from "../lib/useNow";
import { Icon, type IconName } from "../shell/icons";
import { VirtualTable, type Column } from "../table/VirtualTable";
import { DATE_WIDTH, UTC_WIDTH } from "../table/widths";
import "../styles/fleet.css";
import { NoMatch } from "../ui/bits";
import { clusterTint, KubernetesCell, LabelChips, ModeBox, ReadyCell, Reported, StateCell, TalosCell, useAgentBehind } from "../ui/clusterCells";
import { PageHeader } from "../ui/page";
import { RowMenu } from "../ui/menu";
import { MidName } from "../ui/names";
import { Choice } from "../ui/Choice";

// The wizards are parts of this screen with addresses of their own, each loaded when first opened.
const AddPanel = lazy(() => import("./ClustersAdd"));
const RemovePanel = lazy(() => import("./ClustersRemove"));
type WizardOpen = { kind: "add" } | { kind: "connect" | "remove"; id: string };

// Below this width the list leaves out Kubernetes and Labels (both on the
// cluster's page) and State takes the room the others leave, so that the
// table fits a 1024 px screen without scrolling sideways.
const NARROW = "(max-width: 1099px)";
const narrowNow = () => window.matchMedia?.(NARROW).matches ?? false;
const onNarrow = (f: () => void) => {
  const m = window.matchMedia?.(NARROW);
  m?.addEventListener?.("change", f);
  return () => m?.removeEventListener?.("change", f);
};

/** The columns a person may add; off until they are asked for, and kept in this browser. */
const OPTIONAL = [
  { id: "created", label: "Added" },
  { id: "version", label: "Agent version" },
  { id: "joined", label: "Attached" },
] as const;
type Optional = (typeof OPTIONAL)[number]["id"];
const COLUMNS_KEY = "minosd.clusters.columns";

function readColumns(): Optional[] {
  try {
    const v = JSON.parse(localStorage.getItem(COLUMNS_KEY) ?? "[]") as unknown;
    return Array.isArray(v) ? OPTIONAL.map((o) => o.id).filter((id) => v.includes(id)) : [];
  } catch {
    return [];
  }
}

function keepColumns(ids: Optional[]) {
  try {
    localStorage.setItem(COLUMNS_KEY, JSON.stringify(ids));
  } catch {
    // Storage blocked: the choice lasts for this page.
  }
}

const PAGE = 100;

/** Two lines a row (--row in fleet.css). */
const ROW2 = 48;

const views: { label: string; q: string; icon?: IconName; tone?: string }[] = [
  { label: "All", q: "" },
  { label: "Degraded or unhealthy", q: "health:degraded health:unhealthy", icon: "circle-x", tone: "crit" },
  { label: "Agent not connected", q: "agent:stale agent:disconnected", icon: "triangle-alert", tone: "warn" },
  { label: "Waiting for agent", q: "agent:pending", icon: "circle", tone: "off" },
];

const sorts: readonly string[] = Object.values(ClusterSort);

export default function Clusters() {
  const [search, setSearch] = useSearchParams();
  const q = search.get("q") ?? "";
  const sortParam = search.get("sort") ?? "name";
  const sort = (sorts.includes(sortParam) ? sortParam : "name") as ClusterSort;
  const now = useNow();

  // The field follows the address; typing updates the address a moment later,
  // a quick filter at once.
  const [text, setText] = useState(q);
  const [shownQ, setShownQ] = useState(q);
  if (q !== shownQ) {
    setShownQ(q);
    if (q !== text.trim()) {
      setText(q);
    }
  }
  const applyQ = useCallback(
    (value: string) =>
      setSearch(
        (s) => {
          const n = new URLSearchParams(s);
          if (value.trim()) {
            n.set("q", value.trim());
          } else {
            n.delete("q");
          }
          return n;
        },
        { replace: true },
      ),
    [setSearch],
  );
  useEffect(() => {
    if (text.trim() === q) {
      return;
    }
    const t = setTimeout(() => applyQ(text), 250);
    return () => clearTimeout(t);
  }, [text, q, applyQ]);

  const parsed = parseClusterFilter(q);
  const typed = parseClusterFilter(text);
  const filterKey = JSON.stringify(parsed.params ?? {});
  const params = useMemo(() => ({ ...(JSON.parse(filterKey) as ClusterFilter), sort }), [filterKey, sort]);
  const fetchPage = useCallback(
    (cursor: string | undefined, signal: AbortSignal) => listClusters({ ...params, pageSize: PAGE, ...(cursor ? { cursor } : {}) }, { signal }),
    [params],
  );

  const [loaded, setLoaded] = useState<{ n: number; more: boolean } | null>(null);
  const onLoaded = useCallback((n: number, more: boolean) => setLoaded({ n, more }), []);

  // The open wizard is in the address (?wizard=add, ?wizard=remove&cluster=<id>), so that a
  // cluster's page can open one here; the address never holds more than the cluster's id.
  const wz = search.get("wizard");
  const wid = search.get("cluster") ?? "";
  const wizard: WizardOpen | null = wz === "add" ? { kind: "add" } : (wz === "connect" || wz === "remove") && wid ? { kind: wz, id: wid } : null;
  const [removed, setRemoved] = useState("");
  const setWizard = useCallback(
    (w: WizardOpen | null) => {
      // The line that says a cluster was removed goes with the next action.
      if (w) {
        setRemoved("");
      }
      setSearch(
        (cur) => {
          const n = new URLSearchParams(cur);
          n.delete("wizard");
          n.delete("cluster");
          if (w) {
            n.set("wizard", w.kind);
            if (w.kind !== "add") {
              n.set("cluster", w.id);
            }
          }
          return n;
        },
        { replace: true },
      );
    },
    [setSearch],
  );
  // ... or after a few seconds.
  useEffect(() => {
    if (!removed) {
      return;
    }
    const t = setTimeout(() => setRemoved(""), 8000);
    return () => clearTimeout(t);
  }, [removed]);
  const close = useCallback(() => setWizard(null), [setWizard]);
  // The cluster removed from the hub: what was read of it is dropped once its panel is gone.
  const drop = useRef("");
  const onRemoved = useCallback(
    (name: string) => {
      drop.current = wid;
      setWizard(null);
      setRemoved(name);
    },
    [setWizard, wid],
  );
  const client = useQueryClient();
  const open = wizard !== null;
  useEffect(() => {
    if (!open && drop.current) {
      const id = drop.current;
      drop.current = "";
      const base = `/api/v1alpha1/clusters/${id}`;
      client.removeQueries({ predicate: (q) => String(q.queryKey[0]) === base || String(q.queryKey[0]).startsWith(`${base}/`) });
    }
  }, [open, client]);
  const me = useQuery(meQuery());
  const attach = canAttach(me.data);
  useScreenKey("n", () => setWizard({ kind: "add" }), { enabled: attach });
  const [shown, setShown] = useState<Optional[]>(readColumns);
  const [picking, setPicking] = useState(false);
  const toggle = (id: Optional) =>
    setShown((cur) => {
      const next = cur.includes(id) ? cur.filter((x) => x !== id) : OPTIONAL.map((o) => o.id).filter((x) => x === id || cur.includes(x));
      keepColumns(next);
      return next;
    });

  const setSort = (s: string) =>
    setSearch((cur) => {
      const n = new URLSearchParams(cur);
      if (s === "name") {
        n.delete("sort");
      } else {
        n.set("sort", s);
      }
      return n;
    });

  const behind = useAgentBehind();
  const narrow = useSyncExternalStore(onNarrow, narrowNow);
  // Two lines a row: the state with what it rests on, ready with control
  // planes and workers beneath. The fixed widths leave Labels the rest; the
  // optional columns are wider than that, and shown the table scrolls.
  const columns = useMemo<Column<Cluster>[]>(
    () => [
      { id: "name", header: "Name", width: narrow ? "144px" : "160px", sort: "name", cell: (c) => <MidName name={c.name} /> },
      { id: "state", header: "State", width: narrow ? undefined : "210px", cell: (c) => <StateCell c={c} now={now} /> },
      { id: "mode", header: "Mode", width: "92px", cell: (c) => <ModeBox c={c} behind={behind(c)} /> },
      { id: "talos", header: "Talos", width: narrow ? "88px" : "132px", cell: (c) => <TalosCell c={c} now={now} /> },
      ...(narrow ? [] : [{ id: "kube", header: "Kubernetes", width: "132px", cell: (c: Cluster) => <KubernetesCell c={c} now={now} /> }]),
      { id: "ready", header: "Ready", width: narrow ? "72px" : "84px", align: "r", cell: (c) => <ReadyCell c={c} now={now} /> },
      { id: "seen", header: "Last seen", width: narrow ? "88px" : "92px", cell: (c) => <Reported c={c} now={now} /> },
      ...(shown.includes("version") ? [{ id: "version", header: "Agent version", width: "112px", cell: (c: Cluster) => <span className="mono">{c.attachment.agentVersion ?? "—"}</span> }] : []),
      ...(shown.includes("created")
        ? [{ id: "created", header: "Added", width: DATE_WIDTH, sort: "createdAt", cell: (c: Cluster) => <span className="dim" title={utc(c.createdAt)}>{c.createdAt.slice(0, 10)}</span> }]
        : []),
      ...(shown.includes("joined") ? [{ id: "joined", header: "Attached", width: UTC_WIDTH, cell: (c: Cluster) => (c.attachment.attachedAt ? <span className="mono">{utc(c.attachment.attachedAt)}</span> : <span className="dim">—</span>) }] : []),
      ...(narrow ? [] : [{ id: "labels", header: "Labels", cell: (c: Cluster) => <LabelChips labels={c.labels} /> }]),
      {
        id: "actions",
        header: "Actions",
        head: <span className="vh">Actions</span>,
        width: "60px",
        align: "r",
        cell: (c) => (
          <RowMenu
            row
            label={`Actions for ${c.name}`}
            items={[
              ...(c.attachment.state === "pending" ? [{ label: "Attach…", onSelect: () => setWizard({ kind: "connect", id: c.id }) }] : []),
              canOperate(me.data, c.id)
                ? { label: c.attachment.state === "detached" ? "Delete record…" : "Detach…", danger: true, onSelect: () => setWizard({ kind: "remove", id: c.id }) }
                : { label: c.attachment.state === "detached" ? "Delete record…" : "Detach…", why: ROLE_WHY.remove },
            ]}
          />
        ),
      },
    ],
    [now, shown, setWizard, narrow, me.data, behind],
  );

  const mode = parsed.params?.mode?.length === 1 ? (parsed.params.mode[0] ?? "") : "";
  const setMode = (m: string) => {
    const next = [...text.trim().split(/\s+/).filter((w) => w && !w.startsWith("mode:")), ...(m ? [`mode:${m}`] : [])].join(" ");
    setText(next);
    applyQ(next);
  };

  return (
    <>
      <PageHeader
        title="Clusters"
        facts={typed.error || parsed.error || !loaded ? "" : `${count(loaded.n)}${loaded.more ? "+" : ""}`}
        actions={
          me.isPending ? undefined : attach ? (
            <button type="button" className="btn primary" aria-keyshortcuts="n" title="Attach cluster (n)" onClick={() => setWizard({ kind: "add" })}>
              <Icon name="plus" />
              Attach cluster
            </button>
          ) : (
            <Gated why={ROLE_WHY.attach}>
              <Icon name="plus" />
              Attach cluster
            </Gated>
          )
        }
      />
      <section className="panel fleet-list" aria-label="Clusters">
        <nav className="tabs" aria-label="Quick views">
          {views.map((v) => {
            const to = new URLSearchParams(search);
            to.delete("q");
            if (v.q) {
              to.set("q", v.q);
            }
            return (
              <Link key={v.label} to={`?${to.toString()}`} aria-current={q === v.q ? "page" : undefined} replace>
                {v.icon && (
                  <span className={`s st ${v.tone}`}>
                    <Icon name={v.icon} />
                  </span>
                )}
                {v.label}
              </Link>
            );
          })}
        </nav>
        <div className="toolbar">
          <div className="fld">
            <Icon name="search" />
            <input
              className="filter"
              data-filter
              value={text}
              onChange={(e) => setText(e.target.value)}
              placeholder="Filter by name, env=prod, health:degraded"
              aria-label="Filter clusters"
              aria-invalid={typed.error ? true : undefined}
              aria-describedby="filter-error"
              spellCheck={false}
              autoComplete="off"
            />
          </div>
          <Choice
            aria-label="Management"
            prefix="Management:"
            value={mode}
            options={[
              { value: "", label: "All" },
              { value: "manage", label: "On" },
              { value: "observe", label: "Off" },
            ]}
            onChange={setMode}
          />
          <span className="sp" />
          <span className="count" aria-live="polite">
            {loaded ? (loaded.more ? `${count(loaded.n)}+ loaded` : plural(loaded.n, "item")) : null}
          </span>
          <span className="rel">
            <button type="button" className="btn" aria-expanded={picking} aria-controls="cols-pop" onClick={() => setPicking((p) => !p)}>
              Columns
            </button>
            {picking && (
              <div
                className="colpop"
                id="cols-pop"
                role="group"
                aria-label="Optional columns"
                onKeyDown={(e) => {
                  if (e.key === "Escape") {
                    e.preventDefault();
                    setPicking(false);
                  }
                }}
              >
                {OPTIONAL.map((o) => (
                  <label key={o.id}>
                    <input type="checkbox" checked={shown.includes(o.id)} onChange={() => toggle(o.id)} />
                    {o.label}
                  </label>
                ))}
              </div>
            )}
          </span>
        </div>
        <div className="ferr" role="status">
          <span id="filter-error">{typed.error ?? (parsed.error ? parsed.error : "")}</span>
          {!typed.error && !parsed.error && removed && <span className="done">{removed} record deleted</span>}
        </div>
        <VirtualTable
          label="Clusters"
          queryKey={getListClustersQueryKey(params)}
          fetchPage={fetchPage}
          enabled={!(typed.error ?? parsed.error)}
          columns={columns}
          rowKey={(c) => c.id}
          rowHref={(c) => `/clusters/${c.id}`}
          rowClass={clusterTint}
          rowHeight={ROW2}
          className="rows2"
          sort={sort}
          onSort={setSort}
          height="calc(100vh - 296px)"
          empty={q ? <NoMatch things="clusters" filter={{ q, setText, apply: applyQ }} /> : "No cluster is attached yet."}
          onLoaded={onLoaded}
          widthsKey="clusters"
        />
      </section>
      {wizard && (
        <Suspense fallback={null}>
          {wizard.kind === "remove" ? (
            <RemovePanel id={wizard.id} onClose={close} onRemoved={onRemoved} />
          ) : (
            <AddPanel id={wizard.kind === "connect" ? wizard.id : undefined} onClose={close} />
          )}
        </Suspense>
      )}
    </>
  );
}
