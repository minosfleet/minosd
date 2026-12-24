// The Access screen's two views for an admin of the fleet: by cluster (a
// cluster, then who reaches it and from where) and by people and groups (a
// person or a group, then what they reach). The server filters every list
// and decides every answer; the console shows it. Give access is one side
// panel (ui/access.tsx), opened here with the chosen cluster filled in.
// Loaded on demand with the Access screen's first view that shows it.

import { useQuery } from "@tanstack/react-query";
import { useState, type ReactNode } from "react";
import { Link, useSearchParams } from "react-router";

import { getGetUserQueryOptions, getListClusterAccessQueryOptions, getListClustersQueryOptions, getListGroupsQueryOptions, getListRoleBindingsQueryOptions, getListUsersQueryOptions } from "../api/gen/minosd";
import type { ClusterAccessSource } from "../api/gen/minosd.schemas";
import { Icon } from "../shell/icons";
import { GiveAccess, labelsText, OnWhere, RoleTag, userName } from "../ui/access";
import { Card } from "../ui/parts";
import { WhoIcon } from "../ui/who";
import "../styles/access.css";

/** Where one grant of a cluster's access comes from, in words. */
function fromText(f: ClusterAccessSource): string {
  if (f.source === "bootstrap") {
    return "Bootstrap admin";
  }
  const on = f.scope === "fleet" ? "all clusters" : f.scope === "labels" ? labelsText(f.clusterLabels) : "this cluster";
  return `${f.role} on ${on}`;
}

/** Who reaches one cluster now and from where, as the hub reads it: a card with its own title and actions. */
export function ClusterAccessTable({ clusterId, admin, title, actions }: { clusterId: string; admin: boolean; title: ReactNode; actions?: ReactNode }) {
  const q = useQuery(getListClusterAccessQueryOptions(clusterId, { pageSize: 200 }));
  const items = q.data?.items ?? [];
  return (
    <Card
      title={title}
      actions={actions}
      footer={
        // Said once the read answered: a line drawn first would change in place.
        q.data && (
          <span role="status">
            <span data-row>{items.length}</span> {items.length === 1 ? "user or group" : "users and groups"}
            {q.data.nextCursor ? " (first 200 shown)" : ""}
          </span>
        )
      }
    >
      {q.isError && <p className="note">Couldn&apos;t load access: {q.error instanceof Error ? q.error.message : "can't connect to minosd"}</p>}
      {/* Drawn once the read answered: a table drawn empty first would move when the rows arrive. */}
      {q.data && (
        <table className="t reach" aria-label="Users and groups with access">
          <thead>
            <tr>
              <th scope="col">User or group</th>
              <th scope="col" className="w-role">
                Role
              </th>
              <th scope="col">Source</th>
            </tr>
          </thead>
          <tbody>
            {items.map((e) => (
              <tr key={`${e.subject.kind}:${e.subject.id}`}>
                <td>
                  <WhoIcon kind={e.subject.kind}>
                    {admin ? (
                      <Link data-row to={e.subject.kind === "user" ? `/access/users/${e.subject.id}` : `/access/people?group=${encodeURIComponent(e.subject.id)}`}>
                        {e.name ?? e.subject.id}
                      </Link>
                    ) : (
                      <span data-row>{e.name ?? e.subject.id}</span>
                    )}
                  </WhoIcon>
                </td>
                <td>
                  <RoleTag role={e.role} />
                </td>
                <td className="from" data-row>
                  {e.from.map(fromText).join("; ")}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </Card>
  );
}

/** By cluster: a searchable list of clusters, then who reaches the chosen one. */
export function ByCluster() {
  const [search, setSearch] = useSearchParams();
  const [text, setText] = useState("");
  const [giving, setGiving] = useState(false);
  const t = text.trim();
  const list = useQuery({ ...getListClustersQueryOptions({ pageSize: 50, ...(t ? { q: t } : {}) }), staleTime: 30_000 });
  const chosen = search.get("cluster") ?? list.data?.items[0]?.id ?? "";
  const cluster = list.data?.items.find((c) => c.id === chosen);
  return (
    <div className="split">
      <aside className="panel">
        <div className="fld">
          <Icon name="search" />
          <input className="filter" aria-label="Find a cluster" placeholder="Find a cluster" value={text} onChange={(e) => setText(e.target.value)} autoComplete="off" spellCheck={false} />
        </div>
        <ul className="picklist" aria-label="Clusters">
          {(list.data?.items ?? []).map((c) => (
            <li key={c.id}>
              <button type="button" aria-current={c.id === chosen ? "true" : undefined} onClick={() => setSearch({ cluster: c.id })}>
                <Icon name="layers" />
                <span data-row>{c.name}</span>
              </button>
            </li>
          ))}
        </ul>
        {list.data?.nextCursor && <p className="chosen">Refine the search to see more clusters.</p>}
      </aside>
      <section>
        {chosen && (
          <ClusterAccessTable
            clusterId={chosen}
            admin
            title={
              <>
                <span data-row>{cluster?.name ?? chosen}</span>{" "}
                <span className="mono dim" data-row>
                  {labelsText(cluster?.labels)}
                </span>
              </>
            }
            actions={
              <button type="button" className="btn primary" onClick={() => setGiving(true)}>
                Assign role
              </button>
            }
          />
        )}
      </section>
      {giving && <GiveAccess cluster={chosen} onClose={() => setGiving(false)} />}
    </div>
  );
}

/** By people and groups: a searchable list of both, then what the chosen one reaches. */
export function ByPeople() {
  const [search, setSearch] = useSearchParams();
  const [text, setText] = useState("");
  const t = text.trim();
  const users = useQuery({ ...getListUsersQueryOptions({ pageSize: 20, sort: "displayName", ...(t ? { q: t } : {}) }), staleTime: 30_000 });
  const groups = useQuery({ ...getListGroupsQueryOptions({ pageSize: 20, ...(t ? { namePrefix: t } : {}) }), staleTime: 30_000 });
  const user = search.get("user") ?? "";
  const group = search.get("group") ?? "";
  return (
    <div className="split">
      <aside className="panel">
        <input className="filter" aria-label="Find a user or group" placeholder="Find a user or group" value={text} onChange={(e) => setText(e.target.value)} autoComplete="off" spellCheck={false} />
        <ul className="picklist" aria-label="Users and groups">
          {(groups.data?.items ?? []).map((g) => (
            <li key={`g:${g.name}`}>
              <button type="button" aria-current={g.name === group ? "true" : undefined} onClick={() => setSearch({ group: g.name })}>
                <WhoIcon kind="group">
                  <span className="vh">Group </span>
                  <span className="mono" data-row>
                    {g.name}
                  </span>
                </WhoIcon>
              </button>
            </li>
          ))}
          {(users.data?.items ?? []).map((u) => (
            <li key={`u:${u.id}`}>
              <button type="button" aria-current={u.id === user ? "true" : undefined} onClick={() => setSearch({ user: u.id })}>
                <WhoIcon kind="user">
                  <span className="vh">User </span>
                  <span data-row>{userName(u, u.id)}</span>
                </WhoIcon>
              </button>
            </li>
          ))}
        </ul>
      </aside>
      <section>{user ? <PersonReach id={user} /> : group ? <GroupReach name={group} /> : null}</section>
    </div>
  );
}

/** What a person reaches now, part by part, as the hub decides it. */
function PersonReach({ id }: { id: string }) {
  const q = useQuery(getGetUserQueryOptions(id));
  const u = q.data;
  if (!u) {
    return null;
  }
  return (
    <Card
      title={
        <WhoIcon kind="user">
          <span data-row>{userName(u, u.id)}</span>
        </WhoIcon>
      }
      actions={
        <Link className="btn" to={`/access/users/${u.id}`}>
          Open
        </Link>
      }
    >
      <table className="t reach" aria-label="Roles of this user">
        <thead>
          <tr>
            <th scope="col" className="w-role">
              Role
            </th>
            <th scope="col">Scope</th>
            <th scope="col">Source</th>
          </tr>
        </thead>
        <tbody>
          {u.access.map((a, i) => (
            <tr key={i}>
              <td>
                <RoleTag role={a.role} />
              </td>
              <td>
                <OnWhere scope={a.scope} ids={a.clusterIds} labels={a.clusterLabels} bare />
              </td>
              <td className="from" data-row>
                {a.source === "bootstrap" ? "Bootstrap admin" : a.source === "group" ? `Group ${a.group ?? ""}` : "Direct"}
              </td>
            </tr>
          ))}
        </tbody>
      </table>
      {u.access.length === 0 && <p className="note">{u.disabled ? "User disabled, roles have no effect" : "No roles"}</p>}
    </Card>
  );
}

/** What a group's bindings give its members. */
function GroupReach({ name }: { name: string }) {
  const q = useQuery(getListRoleBindingsQueryOptions({ subjectKind: ["group"], subjectId: [name], pageSize: 200 }));
  const items = q.data?.items ?? [];
  return (
    <Card
      title={
        <WhoIcon kind="group">
          <span className="mono" data-row>
            {name}
          </span>
        </WhoIcon>
      }
    >
      <table className="t reach" aria-label="Roles of this group">
        <thead>
          <tr>
            <th scope="col" className="w-role">
              Role
            </th>
            <th scope="col">Scope</th>
          </tr>
        </thead>
        <tbody>
          {items.map((b) => (
            <tr key={b.id}>
              <td>
                <RoleTag role={b.role} />
              </td>
              <td>
                <OnWhere scope={b.scope} ids={b.clusterIds} labels={b.clusterLabels} bare />
                {b.notInEffect && " (not in effect)"}
              </td>
            </tr>
          ))}
        </tbody>
      </table>
      {q.data && items.length === 0 && <p className="note">No roles</p>}
    </Card>
  );
}
