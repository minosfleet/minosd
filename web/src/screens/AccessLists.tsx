// The access screen's tables for an admin of the fleet (users, the audit
// log) and the tokens tab everyone has. Loaded on demand when one of these
// tabs is first shown. A token's value is shown once, when it is issued
// (ui/ShownOnce), and never again.

import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useCallback, useId, useMemo, useRef, useState, type FormEvent, type ReactNode } from "react";
import { Link, useSearchParams } from "react-router";

import { ApiError } from "../api/fetcher";
import {
  createToken,
  deleteToken,
  getListAuditEventsQueryKey,
  getListTokensQueryKey,
  getListUsersQueryKey,
  getGetAuditEventQueryOptions,
  listAuditEvents,
  listTokens,
  listUsers,
} from "../api/gen/minosd";
import {
  AuditEventSort,
  Role,
  TokenSort,
  UserSort,
  type AuditEvent,
  type Token,
  type TokenCreate,
  type User,
} from "../api/gen/minosd.schemas";
import { parse, parseAuditFilter, type Parsed } from "../lib/filters";
import { ago, utc } from "../lib/format";
import { answerLost, attemptFor, idempotent, type Attempt } from "../lib/issue";
import { useNow } from "../lib/useNow";
import { Icon } from "../shell/icons";
import { VirtualTable, type Column } from "../table/VirtualTable";
import { useServerPages } from "../api/paged";
import { Facts, Status } from "../ui/bits";
import { StateBadge } from "../ui/page";
import { Card, Details } from "../ui/parts";
import { Confirm } from "../ui/Dialog";
import { FilterBar, NoMatch, useParsedFilter, type Chip } from "../ui/filter";
import { ClusterLink, useClusterNames } from "../ui/names";
import { ShownOnce } from "../ui/ShownOnce";
import { ScopeFields, type Where } from "../ui/access";
import { meQuery } from "../shell/session";
import { WhoIcon } from "../ui/who";
import { UTC_WIDTH } from "../table/widths";
import "../styles/access.css";

/** The sort of a list, kept in the address; the default is left out of it. */
function useSort<T extends string>(allowed: Record<string, T>, fallback: T): [T, (s: string) => void] {
  const [search, setSearch] = useSearchParams();
  const raw = search.get("sort") ?? fallback;
  const sort = ((Object.values(allowed) as string[]).includes(raw) ? raw : fallback) as T;
  const set = useCallback(
    (s: string) =>
      setSearch((cur) => {
        const n = new URLSearchParams(cur);
        if (s === fallback) {
          n.delete("sort");
        } else {
          n.set("sort", s);
        }
        return n;
      }),
    [setSearch, fallback],
  );
  return [sort, set];
}

function useLoaded() {
  const [loaded, setLoaded] = useState<{ n: number; more: boolean } | null>(null);
  const onLoaded = useCallback((n: number, more: boolean) => setLoaded({ n, more }), []);
  return [loaded, onLoaded] as const;
}

const LIST_HEIGHT = "max(196px, calc(100vh - 440px))";

/** A tab's list in one card: its title, then the filter as the toolbar, the table, and a line at its foot. */
function ListCard({ title, foot, children }: { title: string; foot: string; children: ReactNode }) {
  return <Card title={title} footer={foot}>{children}</Card>;
}

// ---------------------------------------------------------------- users

function parseUserFilter(text: string): Parsed<{ disabled?: boolean; q?: string }> {
  return parse<{ disabled?: boolean; q?: string }>(
    text,
    {
      disabled: (p, v) => (v === "yes" || v === "no" ? void (p.disabled = v === "yes") : "disabled is yes or no"),
    },
    "disabled: or words",
  );
}

export function Users() {
  const now = useNow();
  const { filter, params, error, enabled } = useParsedFilter(parseUserFilter);
  const [sort, setSort] = useSort(UserSort, "displayName");
  const [loaded, onLoaded] = useLoaded();
  const query = useMemo(() => ({ ...params, sort }), [params, sort]);
  const fetchPage = useCallback(
    (cursor: string | undefined, signal: AbortSignal) => listUsers({ ...query, pageSize: 100, ...(cursor ? { cursor } : {}) }, { signal }),
    [query],
  );
  const columns = useMemo<Column<User>[]>(
    () => [
      { id: "name", header: "Name", width: "210px", sort: "displayName", cell: (u) => <WhoIcon kind="user">{u.displayName || u.subject}</WhoIcon> },
      { id: "email", header: "E-mail", width: "220px", cell: (u) => u.email ?? <span className="dim">—</span> },
      { id: "state", header: "State", width: "100px", cell: (u) => <Status tone={u.disabled ? "off" : "ok"} word={u.disabled ? "disabled" : "active"} /> },
      { id: "issuer", header: "Identity", cell: (u) => <span className="mono dim" title={`${u.issuer} ${u.subject}`}>{u.issuer} · {u.subject}</span> },
      { id: "signin", header: "Last sign-in", width: "110px", align: "r", cell: (u) => (u.lastSignInAt ? ago(u.lastSignInAt, now) : <span className="dim">never</span>) },
      { id: "created", header: "Recorded", width: UTC_WIDTH, sort: "createdAt", cell: (u) => <span className="dim">{utc(u.createdAt)}</span> },
      {
        id: "bindings",
        header: "Roles",
        width: "100px",
        cell: (u) => (
          <Link to={`/access/bindings?q=${encodeURIComponent(`user:${u.id}`)}`}>
            access<span className="vh"> of {u.displayName || u.subject}</span>
          </Link>
        ),
      },
    ],
    [now],
  );
  return (
    <ListCard title="Users" foot="Recorded at first sign-in">
      <FilterBar
        label="Filter users"
        placeholder="name, disabled:yes"
        filter={filter}
        error={error}
        chips={[
          { label: "All", q: "" },
          { label: "Active", q: "disabled:no" },
          { label: "Disabled", q: "disabled:yes" },
        ]}
        loaded={loaded}
      >
      </FilterBar>
      <VirtualTable
        label="Users"
        queryKey={getListUsersQueryKey(query)}
        fetchPage={fetchPage}
        enabled={enabled}
        columns={columns}
        rowKey={(u) => u.id}
        rowHref={(u) => `/access/users/${u.id}`}
        sort={sort}
        onSort={setSort}
        height={LIST_HEIGHT}
        empty={filter.q ? <NoMatch things="users" filter={filter} /> : "Nobody has signed in yet."}
        onLoaded={onLoaded}
      />
    </ListCard>
  );
}

// ---------------------------------------------------------------- role bindings

const roleChips: Chip[] = [
  { label: "All", q: "" },
  { label: "Admin", q: "role:admin" },
  { label: "Operator", q: "role:operator" },
  { label: "Viewer", q: "role:viewer" },
];

function ScopeList({ scope, ids }: { scope: string; ids: string[] }) {
  const names = useClusterNames();
  if (scope === "fleet") {
    return <span>the whole fleet</span>;
  }
  return (
    <span title={ids.join(", ")}>
      {ids.slice(0, 3).map((id, i) => (
        <span key={id}>
          {i > 0 && ", "}
          <ClusterLink id={id} names={names} />
        </span>
      ))}
      {ids.length > 3 && <span className="dim"> and {ids.length - 3} more</span>}
    </span>
  );
}

// ---------------------------------------------------------------- tokens

function parseTokenFilter(text: string): Parsed<{ role?: Role[] }> {
  const t = text.trim();
  if (!t) {
    return { params: {} };
  }
  const roles: Role[] = [];
  for (const w of t.split(/\s+/)) {
    const r = w.startsWith("role:") ? w.slice(5) : "";
    if (!(Object.values(Role) as string[]).includes(r)) {
      return { error: `use role:${Object.values(Role).join(", role:")}` };
    }
    roles.push(r as Role);
  }
  return { params: { role: roles } };
}

export function Tokens() {
  const now = useNow();
  const client = useQueryClient();
  const { filter, params, error, enabled } = useParsedFilter(parseTokenFilter);
  const [sort, setSort] = useSort(TokenSort, "-createdAt");
  const [loaded, onLoaded] = useLoaded();
  const [revoking, setRevoking] = useState<Token | null>(null);
  const query = useMemo(() => ({ ...params, sort }), [params, sort]);
  const fetchPage = useCallback(
    (cursor: string | undefined, signal: AbortSignal) => listTokens({ ...query, pageSize: 100, ...(cursor ? { cursor } : {}) }, { signal }),
    [query],
  );
  const columns = useMemo<Column<Token>[]>(
    () => [
      {
        id: "desc",
        header: "Description",
        width: "240px",
        cell: (t) => (
          <span title={t.description}>
            <WhoIcon kind="token">{t.description}</WhoIcon>
          </span>
        ),
      },
      { id: "role", header: "Role", width: "92px", cell: (t) => <span className={`tag ${t.role === "admin" ? "acc" : ""}`}>{t.role}</span> },
      { id: "scope", header: "On", cell: (t) => <ScopeList scope={t.scope} ids={t.clusterIds} /> },
      {
        id: "expires",
        header: "Expires",
        width: UTC_WIDTH,
        sort: "expiresAt",
        cell: (t) =>
          Date.parse(t.expiresAt) <= now ? <Status tone="off" word="expired" /> : <span className="mono">{utc(t.expiresAt)}</span>,
      },
      { id: "used", header: "Last used", width: "96px", align: "r", cell: (t) => (t.lastUsedAt ? ago(t.lastUsedAt, now) : <span className="dim">never</span>) },
      { id: "created", header: "Created", width: "96px", align: "r", sort: "createdAt", cell: (t) => ago(t.createdAt, now) },
      {
        id: "revoke",
        header: "Revoke",
        width: "92px",
        cell: (t) => (
          <button type="button" className="btn sm" onClick={() => setRevoking(t)}>
            Revoke<span className="vh"> {t.description} {t.id}</span>
          </button>
        ),
      },
    ],
    [now],
  );
  return (
    <>
    <ListCard title="Tokens" foot="A token never holds more than its creator">
      <IssueToken />
      <FilterBar
        label="Filter tokens"
        placeholder="role:operator"
        filter={filter}
        error={error}
        chips={roleChips}
        loaded={loaded}
      />
      <VirtualTable
        label="Tokens"
        queryKey={getListTokensQueryKey(query)}
        fetchPage={fetchPage}
        enabled={enabled}
        columns={columns}
        rowKey={(t) => t.id}
        sort={sort}
        onSort={setSort}
        height={LIST_HEIGHT}
        empty={filter.q ? <NoMatch things="tokens" filter={filter} /> : "No tokens yet."}
        onLoaded={onLoaded}
      />
      </ListCard>
      {revoking && (
        <Confirm
          title="Revoke the token?"
          text="It stops working at once. Whatever uses it (minosctl, CI, Terraform) is refused."
          action="Revoke the token"
          onCancel={() => setRevoking(null)}
          onConfirm={async () => {
            await deleteToken(revoking.id);
            setRevoking(null);
            void client.invalidateQueries({ predicate: (q) => String(q.queryKey[0]).startsWith("/api/v1alpha1/tokens") });
          }}
        >
          {/* Descriptions repeat; the id and the times tell one token from another. */}
          <Facts
            items={[
              ["Description", revoking.description],
              ["Id", <span className="mono">{revoking.id}</span>],
              ["Role", revoking.role],
              ["Created", <span className="mono">{utc(revoking.createdAt)}</span>],
              ["Expires", <span className="mono">{utc(revoking.expiresAt)}</span>],
              ["Last used", revoking.lastUsedAt ? <span className="mono">{utc(revoking.lastUsedAt)}</span> : "never"],
            ]}
          />
        </Confirm>
      )}
    </>
  );
}

const lifetimes: [string, number][] = [
  ["30 days", 30],
  ["90 days", 90],
  ["1 year", 365],
];

/** Issuing a hub token, for the whole fleet or chosen clusters: never more than its creator holds. Its value is shown once. */
function IssueToken() {
  const client = useQueryClient();
  const ids = { desc: useId(), role: useId(), life: useId() };
  const [description, setDescription] = useState("");
  const [role, setRole] = useState<Role>("viewer");
  // A person whose roles hold on chosen clusters only cannot give a token the whole fleet.
  const me = useQuery(meQuery()).data;
  const fleetWide = Boolean(me?.grants.some((g) => g.scope === "fleet"));
  const [chosen, setWhere] = useState<Where | null>(null);
  const where: Where = chosen ?? { scope: fleetWide ? "fleet" : "clusters", ids: [], labels: "" };
  const [life, setLife] = useState(1);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [issued, setIssued] = useState<{ secret: string; description: string; expiresAt: string; role: Role; clusters: number } | null>(null);
  // State is set on the next render; the lock holds from the first call.
  const inFlight = useRef(false);
  const lost = useRef<Attempt<TokenCreate> | null>(null);

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    const what = description.trim();
    if (!what || inFlight.current) {
      return;
    }
    inFlight.current = true;
    setBusy(true);
    setError("");
    const days = lifetimes[life]?.[1] ?? 90;
    const scope = role === "admin" ? ("fleet" as const) : where.scope === "clusters" ? ("clusters" as const) : ("fleet" as const);
    const clusterIds = scope === "clusters" ? where.ids : [];
    const attempt = attemptFor(lost.current, JSON.stringify([what, role, life, scope, clusterIds]), () => ({
      description: what,
      role,
      scope,
      clusterIds,
      expiresAt: new Date(Date.now() + days * 86_400_000).toISOString(),
    }));
    try {
      const t = await createToken(attempt.body, idempotent(attempt.key));
      lost.current = null;
      setIssued({ secret: t.secret, description: t.description, expiresAt: t.expiresAt, role: t.role, clusters: t.scope === "clusters" ? t.clusterIds.length : 0 });
      setDescription("");
    } catch (err) {
      if (answerLost(err)) {
        lost.current = attempt;
        setError("The answer was lost: a token may exist unseen. Revoke any you did not see, or create it again: the hub names the same token.");
      } else {
        lost.current = null;
        setError(
          err instanceof ApiError && err.status === 403
            ? `Not created: a token gets no more than you hold. ${scope === "fleet" ? "Choose the clusters you hold the role on, or a lower role." : "Choose a lower role, or clusters you hold it on."}`
            : `Not created: ${err instanceof ApiError ? err.message : "the hub refused"}`,
        );
      }
    } finally {
      inFlight.current = false;
      setBusy(false);
      void client.invalidateQueries({ predicate: (q) => String(q.queryKey[0]).startsWith("/api/v1alpha1/tokens") });
    }
  };

  return (
    <form className="issue" onSubmit={(e) => void submit(e)} aria-label="Create a token">
      <Icon name="key-round" />
      <label htmlFor={ids.desc}>For</label>
      <input
        id={ids.desc}
        className="filter plain"
        value={description}
        onChange={(e) => setDescription(e.target.value)}
        placeholder="CI of the platform repo"
        maxLength={255}
        autoComplete="off"
      />
      <label htmlFor={ids.role}>Role</label>
      <select
        id={ids.role}
        className="sel"
        value={role}
        onChange={(e) => {
          setRole(e.target.value as Role);
          setError("");
        }}
      >
        {Object.values(Role).map((r) => (
          <option key={r} value={r}>
            {r}
          </option>
        ))}
      </select>
      <label htmlFor={ids.life}>Valid for</label>
      <select id={ids.life} className="sel" value={life} onChange={(e) => setLife(Number(e.target.value))}>
        {lifetimes.map(([label], i) => (
          <option key={label} value={i}>
            {label}
          </option>
        ))}
      </select>
      {role !== "admin" && (
        <ScopeFields
          noLabels
          where={where}
          onChange={(w) => {
            setWhere(w);
            setError("");
          }}
        />
      )}
      <button type="submit" className="btn primary" disabled={busy || !description.trim() || (role !== "admin" && where.scope === "clusters" && where.ids.length === 0)}>
        Create a token
      </button>
      <span className="ferr" role="status">
        {error}
      </span>
      {issued && (
        <ShownOnce
          title={`Token: ${issued.description}`}
          what="token"
          revoke="revoke it in the list of tokens"
          secret={issued.secret}
          rows={[
            ["Role", `${issued.role} on ${issued.clusters ? (issued.clusters === 1 ? "1 cluster" : `${issued.clusters} clusters`) : "the whole fleet"}, never more than yours`],
            ["Valid", `until ${utc(issued.expiresAt)}`],
            ["Use as", <code>Authorization: Bearer …</code>],
          ]}
          onClose={() => setIssued(null)}
        />
      )}
    </form>
  );
}

// ---------------------------------------------------------------- audit log

const outcomeTone: Record<string, string> = { success: "ok", denied: "warn", failed: "crit" };

/** An instant to the second, in UTC, without the zone: the column says it. */
function seconds(iso: string): string {
  return `${iso.slice(0, 10)} ${iso.slice(11, 19)}`;
}

/**
 * Who did it: the kind as an icon, a user by the name the hub gives (the id as its title, or beside
 * it with full), linking to their page; else the id.
 */
function AuditActor({ a, full = false }: { a: AuditEvent["actor"]; full?: boolean }) {
  return (
    <WhoIcon kind={a.kind}>
      {a.kind === "user" && a.id ? (
        <>
          <Link className={a.name ? undefined : "mono"} to={`/access/users/${encodeURIComponent(a.id)}`} title={a.id}>
            {a.name ?? a.id}
          </Link>
          {full && a.name && <span className="dim mono small"> {a.id}</span>}
        </>
      ) : a.id ? (
        <span className="mono" title={`${a.kind} ${a.id}`}>
          {a.id}
        </span>
      ) : (
        a.kind
      )}
    </WhoIcon>
  );
}

/** What it was done on: a cluster by its name, anything else by its kind and id. */
function AuditObject({ r, names }: { r: AuditEvent["resource"]; names: Map<string, string> | undefined }) {
  if (!r) {
    return <span className="dim">—</span>;
  }
  if (r.type === "clusters" && r.id) {
    return <ClusterLink id={r.id} names={names} />;
  }
  return (
    <span title={`${r.type} ${r.id ?? ""}`}>
      <span className="dim">{r.type}</span>
      {r.id && <span className="mono"> {r.id}</span>}
    </span>
  );
}

function AuditStatus({ e }: { e: AuditEvent }) {
  return e.outcome === "success" ? (
    <span className="mono">{e.status}</span>
  ) : (
    <>
      <StateBadge tone={outcomeTone[e.outcome] ?? "off"} word={String(e.status)} /> <span className="dim">{e.outcome}</span>
    </>
  );
}

export function Audit() {
  const now = useNow();
  const names = useClusterNames();
  const [search] = useSearchParams();
  const { filter, params, error, enabled } = useParsedFilter(parseAuditFilter);
  const [sort, setSort] = useSort(AuditEventSort, "-time");
  const [loaded, onLoaded] = useLoaded();
  // The log names its objects by id, and the Object column shows a cluster by its name: a word of
  // the search that is a cluster's name is sent as that cluster's id, so that what is seen is found.
  const query = useMemo(() => {
    const ids = new Map([...(names ?? [])].map(([id, name]) => [name.toLowerCase(), id]));
    const q = params.q
      ?.split(/\s+/)
      .map((w) => ids.get(w.toLowerCase()) ?? w)
      .join(" ");
    return { ...params, ...(q ? { q } : {}), sort };
  }, [params, sort, names]);
  const fetchPage = useCallback(
    (cursor: string | undefined, signal: AbortSignal) => listAuditEvents({ ...query, pageSize: 100, ...(cursor ? { cursor } : {}) }, { signal }),
    [query],
  );
  // The entry chosen (?entry=<id>) is shown beside the list from the rows the
  // list read: the same pages, no other request.
  const pages = useServerPages(getListAuditEventsQueryKey(query), fetchPage, enabled);
  const entryId = search.get("entry") ?? "";
  const listed = entryId ? pages.rows.find((e) => e.id === entryId) : undefined;
  // An entry older than the pages read (a link opened afresh) is read by its id.
  const one = useQuery({ ...getGetAuditEventQueryOptions(entryId), enabled: Boolean(entryId) && !listed, retry: false, staleTime: Infinity });
  const entry = listed ?? (entryId ? one.data : undefined);
  const hrefOf = useCallback(
    (e: AuditEvent) => {
      const n = new URLSearchParams(search);
      n.set("entry", e.id);
      return `/access/audit?${n.toString()}`;
    },
    [search],
  );
  const closeHref = useMemo(() => {
    const n = new URLSearchParams(search);
    n.delete("entry");
    const q = n.toString();
    return q ? `/access/audit?${q}` : "/access/audit";
  }, [search]);
  const columns = useMemo<Column<AuditEvent>[]>(
    () => [
      { id: "time", header: "Time UTC", width: "170px", sort: "time", cell: (e) => <span className="mono">{seconds(e.time)}</span> },
      { id: "actor", header: "Actor", width: "200px", cell: (e) => <AuditActor a={e.actor} /> },
      { id: "action", header: "Action", width: "200px", cell: (e) => <span className="mono">{e.action}</span> },
      {
        id: "resource",
        header: "Object",
        cell: (e) => (
          <>
            <AuditObject r={e.resource} names={names} />
            {e.reason && (
              <span className="dim" title={e.reason} data-row>
                {" "}
                · {e.reason}
              </span>
            )}
          </>
        ),
      },
      { id: "status", header: "Status", width: "140px", cell: (e) => <AuditStatus e={e} /> },
      { id: "from", header: "Source", width: "130px", cell: (e) => <span className="mono dim">{e.sourceAddress ?? "—"}</span> },
    ],
    [names],
  );
  return (
    <div className={entry ? "audit chosen" : "audit"}>
      <ListCard title="Audit log" foot="Changes, sign-ins and refused changes; append-only, no request bodies">
        <FilterBar
          label="Filter the audit log"
          placeholder="who or what, outcome:denied, action:createToken"
          filter={filter}
          error={error}
          chips={[
            { label: "All", q: "" },
            { label: "Denied", q: "outcome:denied" },
            { label: "Failed", q: "outcome:failed" },
          ]}
          loaded={loaded}
        />
        <VirtualTable
          label="Audit log"
          queryKey={getListAuditEventsQueryKey(query)}
          fetchPage={fetchPage}
          enabled={enabled}
          columns={columns}
          rowKey={(e) => e.id}
          rowHref={hrefOf}
          rowClass={(e) => [e.outcome === "denied" ? "den" : e.outcome === "failed" ? "fail" : "", e.id === entryId ? "picked" : ""].filter(Boolean).join(" ") || undefined}
          sort={sort}
          onSort={setSort}
          height={LIST_HEIGHT}
          empty={filter.q ? <NoMatch things="entries" filter={filter} /> : "Nothing is recorded yet."}
          onLoaded={onLoaded}
        />
      </ListCard>
      {entryId && !entry && one.isError && (
        <p className="note stale" role="alert">
          The entry of this link is not in the log: it was dropped with the oldest entries, or the link is not whole.
        </p>
      )}
      {entry && (
        <Card
          className="entry"
          title="Entry"
          actions={
            <Link className="btn sm" to={closeHref} aria-label="Close the entry" title="Close">
              <Icon name="x" />
            </Link>
          }
        >
          <Details
            items={[
              ["Time", <><span className="mono" data-row>{seconds(entry.time)}</span> <span className="dim" data-row>{ago(entry.time, now)} ago</span></>],
              ["Actor", <AuditActor a={entry.actor} full />],
              ["Action", <span className="mono" data-row>{entry.action}</span>],
              ["Object", <AuditObject r={entry.resource} names={names} />],
              ["Status", <><span className="mono" data-row>{entry.status}</span> · <StateBadge tone={outcomeTone[entry.outcome] ?? "off"} word={entry.outcome} /></>],
              ...(entry.reason ? [["Reason", <span data-row>{entry.reason}</span>] as [string, ReactNode]] : []),
              ["Source", <span className="mono" data-row>{entry.sourceAddress ?? "—"}</span>],
              ["User agent", <span className="mono" data-row>{entry.userAgent ?? "—"}</span>],
              ["Request id", <span className="mono" data-row>{entry.requestId ?? "—"}</span>],
              ["Entry id", <span className="mono" data-row>{entry.id}</span>],
            ]}
          />
        </Card>
      )}
    </div>
  );
}
