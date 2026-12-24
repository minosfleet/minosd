// Managing access: the role bindings read whole and grouped into cards by
// role and scope, and the forms and dialogs that add, change and remove a
// binding. The Access tab and a user's page use the same pieces, so
// a binding changes the same way from either.
//
// The API has no grouping: the console reads every binding (paged by the
// server, at most BOUND of them) and groups them here. Only an admin of the
// whole fleet may list bindings, users and groups; the screens ask for them
// only then.

import { useQuery, useQueryClient, type QueryClient } from "@tanstack/react-query";
import { useEffect, useId, useMemo, useRef, useState, type FormEvent, type KeyboardEvent, type ReactNode } from "react";

import { ApiError } from "../api/fetcher";
import {
  createRoleBinding,
  deleteRoleBinding,
  getListClustersQueryOptions,
  getListGroupsQueryKey,
  getListRoleBindingsQueryKey,
  getListUsersQueryKey,
  listGroups,
  listRoleBindings,
  listUsers,
  replaceRoleBinding,
} from "../api/gen/minosd";
import { Role, Scope, type Caller, type GroupsClaimState, type Grant, type Group, type RoleBinding, type RoleBindingCreate, type Subject, type User } from "../api/gen/minosd.schemas";
import type { BindingFilter } from "../lib/filters";
import { answerLost, attemptFor, idempotent, type Attempt } from "../lib/issue";
import { meQuery } from "../shell/session";
import { Facts, Rows, Status } from "./bits";
import { Confirm, Dialog, KEEP_TYPED } from "./Dialog";
import { useClusterNames } from "./names";
import { Choice } from "./Choice";

/** The roles to choose from, each with what it may do. */
export const ROLES = [
  { value: Role.viewer, label: "Viewer", note: "Reads everything except the text of patches" },
  { value: Role.operator, label: "Operator", note: "Changes the clusters it has access to" },
  { value: Role.admin, label: "Admin", note: "Manages users and all clusters" },
];

/** The most bindings, users or groups the console reads to group them. */
export const BOUND = 1000;
const PAGE = 200;

export interface Whole<T> {
  items: T[];
  /** The server had more than BOUND. */
  capped: boolean;
}

/** Every page of a list, up to BOUND items. */
export async function readWhole<T>(page: (cursor: string | undefined) => Promise<{ items: T[]; nextCursor?: string }>): Promise<Whole<T>> {
  const items: T[] = [];
  let cursor: string | undefined;
  do {
    const p = await page(cursor);
    items.push(...p.items);
    cursor = p.nextCursor;
  } while (cursor && items.length < BOUND);
  return { items: items.slice(0, BOUND), capped: Boolean(cursor) || items.length > BOUND };
}

const at = (cursor: string | undefined) => (cursor ? { cursor } : {});

/** The bindings that match a filter, read whole; the server filters. */
export function useAllBindings(filter: BindingFilter = {}, enabled = true) {
  return useQuery({
    queryKey: [...getListRoleBindingsQueryKey(filter), "whole"],
    queryFn: ({ signal }) => readWhole((c) => listRoleBindings({ ...filter, sort: "createdAt", pageSize: PAGE, ...at(c) }, { signal })),
    enabled,
  });
}

/** Every user, by id, and whether that is all of them (read whole, not past the bound, not failed). */
export function useAllUsers(enabled = true): { users: Map<string, User> | undefined; complete: boolean } {
  const q = useQuery({
    queryKey: [...getListUsersQueryKey({ sort: "displayName" }), "whole"],
    queryFn: ({ signal }) => readWhole((c) => listUsers({ sort: "displayName", pageSize: PAGE, ...at(c) }, { signal })),
    enabled,
  });
  const users = useMemo(() => (q.data ? new Map(q.data.items.map((u) => [u.id, u])) : undefined), [q.data]);
  return { users, complete: Boolean(q.data && !q.data.capped && !q.isError) };
}

/** The names of groups the hub has seen at sign-ins. */
export function useSeenGroups(enabled = true): Set<string> | undefined {
  const q = useQuery({
    queryKey: [...getListGroupsQueryKey({}), "whole"],
    queryFn: ({ signal }) => readWhole((c) => listGroups({ pageSize: PAGE, ...at(c) }, { signal })),
    enabled,
  });
  return useMemo(() => (q.data ? new Set(q.data.items.map((g) => g.name)) : undefined), [q.data]);
}

export function useMe(): Caller | undefined {
  return useQuery(meQuery()).data;
}

/** Whether the caller is admin of the whole fleet: the one role that sees and changes access. */
export function fleetAdmin(me: Caller | undefined): boolean {
  return Boolean(me?.grants.some((g) => g.role === "admin" && g.scope === "fleet"));
}

export function userName(u: User | undefined, id: string): string {
  return u ? u.displayName || u.email || u.subject : id;
}

/** After a change of access: every read of bindings, users and groups again, and who the caller is. */
export function refreshAccess(client: QueryClient) {
  void client.invalidateQueries({
    predicate: (q) => /\/(role-bindings|users|groups|tokens|me)\b/.test(String(q.queryKey[0])),
  });
}

// ---------------------------------------------------------------- cards

export interface Card {
  key: string;
  role: Role;
  scope: Scope;
  clusterIds: string[];
  /** The labels, as text, for scope labels; empty otherwise. */
  labels: string;
  /** The labels themselves, for scope labels. */
  clusterLabels?: Record<string, string>;
  lines: RoleBinding[];
}

const rank: Record<string, number> = { admin: 0, operator: 1, viewer: 2 };

export function cardKey(role: string, scope: string, ids: readonly string[]): string {
  return `${role}|${scope}|${[...ids].sort().join(",")}`;
}

/** Bindings grouped by role and scope: admin, operator, viewer; all clusters before chosen ones; groups before people. */
export function cardsOf(bindings: RoleBinding[]): Card[] {
  const cards = new Map<string, Card>();
  for (const b of bindings) {
    const labels = labelsText(b.clusterLabels);
    const key = cardKey(b.role, b.scope, b.clusterIds) + (labels ? `|${labels}` : "");
    let c = cards.get(key);
    if (!c) {
      c = { key, role: b.role, scope: b.scope, clusterIds: [...b.clusterIds].sort(), labels, clusterLabels: b.clusterLabels, lines: [] };
      cards.set(key, c);
    }
    c.lines.push(b);
  }
  const out = [...cards.values()];
  for (const c of out) {
    c.lines.sort((a, b) => (a.subject.kind === b.subject.kind ? 0 : a.subject.kind === "group" ? -1 : 1));
  }
  return out.sort(
    (a, b) =>
      (rank[a.role] ?? 3) - (rank[b.role] ?? 3) ||
      (a.scope === "fleet" ? 0 : 1) - (b.scope === "fleet" ? 0 : 1) ||
      a.key.localeCompare(b.key),
  );
}

/** "on all clusters" or "on prod-eu, prod-us", the names being data; bare, without "on" (a column headed On). */
export function OnWhere({ scope, ids, bare, labels }: { scope: string; ids: readonly string[]; bare?: boolean; labels?: Record<string, string> }) {
  const names = useClusterNames();
  const on = bare ? "" : "on ";
  if (scope === "fleet") {
    return <>{bare ? "All clusters" : "on all clusters"}</>;
  }
  if (scope === "labels") {
    return (
      <>
        {on}clusters with <span data-row>{labelsText(labels)}</span>
      </>
    );
  }
  return (
    <>
      {on}
      <span data-row>{ids.map((id) => names?.get(id) ?? id).join(", ")}</span>
    </>
  );
}

/** A role as a tag; admin stands out. */
export function RoleTag({ role }: { role: string }) {
  return (
    <span className={`tag${role === "admin" ? " acc" : ""}`} data-row>
      {role}
    </span>
  );
}

/** A grant in words, for a heading: "operator on staging". */
export function GrantHead({ g }: { g: Pick<Grant, "role" | "scope" | "clusterIds"> & { clusterLabels?: Record<string, string> } }) {
  return (
    <>
      <RoleTag role={g.role} />
      <OnWhere scope={g.scope} ids={g.clusterIds} labels={g.clusterLabels} />
    </>
  );
}

// ---------------------------------------------------------------- fields

export interface Option {
  value: string;
  label: string;
  hint: string;
}

/** A text field that suggests values from a list, as a combobox: arrows choose, Enter takes, Esc closes. */
export function Combo(p: {
  label: string;
  text: string;
  onText(t: string): void;
  options: Option[];
  onPick(o: Option): void;
  describedBy?: string;
  mono?: boolean;
  autoFocus?: boolean;
  /** false: a plain Enter here never sends the form (a search that only picks). */
  send?: boolean;
}) {
  const id = useId();
  // No option is active until an arrow key chooses one: Enter then takes
  // it; otherwise Enter sends the form with the text as typed, so a typed
  // name is never replaced by another one.
  const [active, setActive] = useState(-1);
  const [closed, setClosed] = useState(false);
  // An option equal to the text comes first.
  const ranked = [...p.options.filter((o) => o.label === p.text), ...p.options.filter((o) => o.label !== p.text)];
  const shown = closed ? [] : ranked.filter((o) => o.label !== p.text || ranked.length > 1);
  const open = shown.length > 0;
  const cur = Math.min(active, shown.length - 1);
  const onKey = (e: KeyboardEvent<HTMLInputElement>) => {
    if (e.key === "ArrowDown" || e.key === "ArrowUp") {
      e.preventDefault();
      setClosed(false);
      setActive((a) => Math.max(0, Math.min(shown.length - 1, a + (e.key === "ArrowDown" ? 1 : -1))));
    } else if (e.key === "Enter" && open && cur >= 0 && !(e.ctrlKey || e.metaKey) && shown[cur] && shown[cur].label !== p.text) {
      e.preventDefault();
      p.onPick(shown[cur]);
      setClosed(true);
    } else if (e.key === "Escape" && open) {
      e.preventDefault();
      e.stopPropagation();
      setClosed(true);
    }
  };
  return (
    <>
      <input
        data-send={p.send === false ? undefined : ""}
        className={`filter plain${p.mono ? " mono" : ""}`}
        role="combobox"
        aria-label={p.label}
        aria-expanded={open}
        aria-controls={`${id}-l`}
        aria-autocomplete="list"
        aria-activedescendant={open && cur >= 0 ? `${id}-${cur}` : undefined}
        aria-describedby={p.describedBy}
        value={p.text}
        autoFocus={p.autoFocus}
        autoComplete="off"
        spellCheck={false}
        maxLength={255}
        onChange={(e) => {
          p.onText(e.target.value);
          setClosed(false);
          setActive(-1);
        }}
        onKeyDown={onKey}
      />
      <ul className="sugg" role="listbox" id={`${id}-l`} aria-label={`${p.label}: suggestions`} hidden={!open}>
        {shown.map((o, i) => (
          <li
            key={o.value}
            id={`${id}-${i}`}
            role="option"
            aria-selected={i === cur}
            onMouseDown={(e) => {
              e.preventDefault();
              p.onPick(o);
              setClosed(true);
            }}
          >
            <span data-row>{o.label}</span>
            <small>{o.hint}</small>
          </li>
        ))}
      </ul>
    </>
  );
}

/** A group's name, with the groups seen at sign-ins offered; a name never seen is warned of, not refused. */
export function GroupField({ text, onText, autoFocus }: { text: string; onText(t: string): void; autoFocus?: boolean }) {
  const warn = useId();
  const prefix = text.trim();
  const q = useQuery({
    queryKey: getListGroupsQueryKey({ namePrefix: prefix, pageSize: 8 }),
    queryFn: ({ signal }) => listGroups({ namePrefix: prefix, pageSize: 8, sort: "-users" }, { signal }),
    enabled: prefix.length > 0,
    staleTime: 30_000,
  });
  const seen: Group[] = q.data?.items ?? [];
  const unseen = prefix.length > 0 && q.isSuccess && !seen.some((g) => g.name === prefix);
  return (
    <>
      <Combo
        label="Group name"
        text={text}
        onText={onText}
        mono
        autoFocus={autoFocus}
        describedBy={unseen ? warn : undefined}
        options={seen.map((g) => ({ value: g.name, label: g.name, hint: `${g.users} ${g.users === 1 ? "user" : "users"}` }))}
        onPick={(o) => onText(o.value)}
      />
      {unseen && (
        <p className="fwarn" id={warn}>
          <span className="s warn" />
          No user has signed in with this group yet. Check the exact name.
        </p>
      )}
    </>
  );
}

/** A person among the users the hub knows, by name or e-mail. */
/** The users a text names exactly, by name, e-mail address or subject, whatever the case. */
function exactly(users: ReadonlyMap<string, User> | undefined, text: string): User[] {
  const typed = text.trim().toLowerCase();
  return typed && users ? [...users.values()].filter((u) => [userName(u, u.id), u.email, u.subject].some((x) => x?.toLowerCase() === typed)) : [];
}

export function PersonField(p: { text: string; onText(t: string): void; onPick(id: string): void; autoFocus?: boolean }) {
  const { users, complete } = useAllUsers();
  const t = p.text.trim().toLowerCase();
  const options = useMemo(() => {
    if (!users || !t) {
      return [];
    }
    return [...users.values()]
      .filter((u) => [u.displayName, u.email, u.subject].some((s) => s?.toLowerCase().includes(t)))
      .slice(0, 8)
      .map((u) => ({ value: u.id, label: userName(u, u.id), hint: u.email ?? u.subject }));
  }, [users, t]);
  // The text names exactly one person: said with the address, so a typed
  // name is seen to be that person before access is given (the list hides
  // an option equal to the text).
  // From every user, as the choice is, not from the options shown.
  const found = exactly(users, p.text).map((u) => ({ label: userName(u, u.id), hint: u.email ?? u.subject }));
  return (
    <>
    <Combo
      label="User name or email"
      text={p.text}
      onText={(v) => {
        p.onText(v);
        // A text that names exactly one person of all the hub knows chooses that person: the list
        // hides an option equal to the text, so there would be nothing left to click. Two people
        // of one name are not chosen between; the line below says who was found. Where the list
        // of users was cut short, one match is not known to be the only one: nobody is chosen.
        const exact = exactly(users, v);
        p.onPick(complete && exact.length === 1 && exact[0] ? exact[0].id : "");
      }}
      autoFocus={p.autoFocus}
      options={options}
      onPick={(o) => {
        p.onText(o.label);
        p.onPick(o.value);
      }}
    />
    {found.length > 1 && (
      <p className="fhint" role="status">
        {found.length} users have this name. Enter the email address.
      </p>
    )}
    {found.length === 1 && found[0] && (
      <p className="fhint" role="status">
        Found: {found[0].label}
        {found[0].hint && found[0].hint !== found[0].label ? ` · ${found[0].hint}` : ""}
      </p>
    )}
    </>
  );
}

/** Where a grant holds, as the form keeps it: labels as typed ("env=prod, team=pay"). */
export interface Where {
  scope: Scope;
  ids: string[];
  labels: string;
}

const labelKey = /^[A-Za-z0-9]([A-Za-z0-9._/-]{0,251}[A-Za-z0-9])?$/;
const labelValue = /^[A-Za-z0-9._-]{0,63}$/;

/** Labels as typed, "env=prod, team=pay": the labels, or why they cannot be read. */
export function parseLabels(text: string): { labels: Record<string, string> } | { error: string } {
  const labels: Record<string, string> = {};
  const parts = text.split(",").map((t) => t.trim()).filter(Boolean);
  if (parts.length === 0) {
    return { error: "Enter at least one label as key=value." };
  }
  for (const part of parts) {
    const [k = "", v, more] = part.split("=").map((t) => t.trim());
    if (v === undefined || more !== undefined || !labelKey.test(k) || !labelValue.test(v)) {
      return { error: `Invalid label: ${part}. Use key=value.` };
    }
    if (Object.hasOwn(labels, k)) {
      return { error: `Duplicate label key: ${k}.` };
    }
    labels[k] = v;
  }
  if (Object.keys(labels).length > 16) {
    return { error: "At most 16 labels." };
  }
  return { labels };
}

/** The labels as the API's label selector of a list: every key with its value. */
export function selectorOf(labels: Record<string, string>): string {
  return Object.entries(labels)
    .map(([k, v]) => `${k}=${v}`)
    .join(",");
}

/** "env=prod, team=pay": labels as the console writes them. */
export function labelsText(labels: Record<string, string> | undefined): string {
  return Object.entries(labels ?? {})
    .map(([k, v]) => `${k}=${v}`)
    .join(", ");
}

/** The clusters whose labels match now, read by the server's label filter. */
export function useMatching(labels: Record<string, string> | undefined) {
  const sel = labels ? selectorOf(labels) : "";
  return useQuery({ ...getListClustersQueryOptions({ label: sel, pageSize: 200 }), enabled: sel !== "", staleTime: 30_000 });
}

/** Where a grant holds: all clusters, clusters by labels with those they match now, or chosen ones found by search. */
export function ScopeFields(p: { where: Where; onChange(w: Where): void; noLabels?: boolean }) {
  const name = useId();
  const w = p.where;
  const parsed = w.scope === "labels" && w.labels.trim() ? parseLabels(w.labels) : undefined;
  const matching = useMatching(parsed && "labels" in parsed ? parsed.labels : undefined);
  const [find, setFind] = useState("");
  const names = useClusterNames();
  const f = find.trim();
  const found = useQuery({ ...getListClustersQueryOptions({ q: f, pageSize: 8 }), enabled: f !== "", staleTime: 30_000 });
  const options = (found.data?.items ?? []).filter((c) => !w.ids.includes(c.id)).map((c) => ({ value: c.id, label: c.name, hint: labelsText(c.labels) }));
  const items = matching.data?.items ?? [];
  return (
    <fieldset className="f">
      <legend>Scope</legend>
      <div className="seg2">
        {(
          [
            ["fleet", "All clusters"],
            ["labels", "Clusters by label"],
            ["clusters", "Selected clusters"],
          ] as const
        ).filter(([s]) => !(p.noLabels && s === "labels")).map(([s, label]) => (
          <label key={s}>
            <input type="radio" name={name} checked={w.scope === s} onChange={() => p.onChange({ ...w, scope: s })} />
            {label}
          </label>
        ))}
      </div>
      {w.scope === "labels" && (
        <>
          <input
            className="filter plain mono"
            aria-label="Labels, as key=value"
            placeholder="env=prod"
            value={w.labels}
            onChange={(e) => p.onChange({ ...w, labels: e.target.value })}
            autoComplete="off"
            spellCheck={false}
          />
          <p className="chosen" role="status">
            {parsed && "error" in parsed
              ? parsed.error
              : matching.data && (
                  <>
                    Matches <span data-row>{matching.data.nextCursor ? "200+" : items.length}</span> {items.length === 1 ? "cluster" : "clusters"}
                    {items.length > 0 && (
                      <>
                        : <span data-row>{items.slice(0, 5).map((c) => c.name).join(", ")}{items.length > 5 ? ", …" : ""}</span>
                      </>
                    )}
                    . Clusters that get these labels later are included.
                  </>
                )}
          </p>
        </>
      )}
      {w.scope === "clusters" && (
        <>
          <Combo
            label="Find a cluster"
            send={false}
            text={find}
            onText={setFind}
            options={options}
            onPick={(o) => {
              p.onChange({ ...w, ids: [...w.ids, o.value] });
              setFind("");
            }}
          />
          <p className="chips">
            {w.ids.map((id) => (
              <span key={id} className="tag">
                <span data-row>{names?.get(id) ?? id}</span>
                <button type="button" className="x" aria-label={`Remove ${names?.get(id) ?? id}`} onClick={() => p.onChange({ ...w, ids: w.ids.filter((x) => x !== id) })}>
                  ×
                </button>
              </span>
            ))}
          </p>
        </>
      )}
    </fieldset>
  );
}

/** The message of a refused write, in the console's words. */
export function refusal(e: unknown): string {
  if (e instanceof ApiError && e.status === 412) {
    return "Changed by someone else. Reload the page and try again.";
  }
  return `Request failed: ${e instanceof ApiError ? e.message : "can't connect to minosd"}`;
}

/**
 * Enter in a form of access: Ctrl Enter (or Cmd Enter) sends it from any
 * field; a plain Enter sends it only from the name field (marked data-send),
 * never from the cluster filter, a radio or a checkbox, where the browser
 * would otherwise send the form by itself.
 */
export function formKeys(e: KeyboardEvent<HTMLFormElement>) {
  if (e.key !== "Enter" || e.defaultPrevented) {
    return;
  }
  if (e.ctrlKey || e.metaKey) {
    e.preventDefault();
    e.currentTarget.requestSubmit();
    return;
  }
  const t = e.target;
  if (t instanceof HTMLInputElement && !t.hasAttribute("data-send")) {
    e.preventDefault();
  }
}

/** What a create came to: done, refused with a message, or not sent because one is in flight. */
export type Created = { kind: "done" } | { kind: "busy" } | { kind: "refused"; message: string };

/** Whether a binding of this subject already gives this role on this scope. */
async function sameBinding(body: RoleBindingCreate): Promise<boolean> {
  const sorted = (ids: readonly string[] | undefined) => JSON.stringify([...(ids ?? [])].sort());
  const labels = (l: Record<string, string> | undefined) => JSON.stringify(Object.entries(l ?? {}).sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0)));
  try {
    const have = await listRoleBindings({ subjectKind: [body.subject.kind], subjectId: [body.subject.id], role: [body.role], pageSize: PAGE });
    return have.items.some(
      (b) =>
        b.subject.kind === body.subject.kind &&
        b.subject.id === body.subject.id &&
        b.role === body.role &&
        b.scope === body.scope &&
        sorted(b.clusterIds) === sorted(body.clusterIds) &&
        labels(b.clusterLabels) === labels(body.clusterLabels),
    );
  } catch {
    return false;
  }
}

/** One create of a binding, repeated with the same key when its answer was lost. */
function useCreate() {
  const client = useQueryClient();
  const lost = useRef<Attempt<RoleBindingCreate> | null>(null);
  const busy = useRef(false);
  return async (body: RoleBindingCreate): Promise<Created> => {
    // A second submit while one is in flight is not sent and is not a success:
    // the form stays open and shows what the first one came to.
    if (busy.current) {
      return { kind: "busy" };
    }
    busy.current = true;
    const attempt = attemptFor(lost.current, JSON.stringify(body), () => body);
    try {
      // The same role on the same scope for the same subject adds nothing, and would stay after
      // the first one is taken back: said, not added. A read that fails does not hold the grant up.
      if (!lost.current && (await sameBinding(body))) {
        return { kind: "refused", message: "This role is already assigned." };
      }
      await createRoleBinding(attempt.body, idempotent(attempt.key));
      lost.current = null;
      return { kind: "done" };
    } catch (e) {
      lost.current = answerLost(e) ? attempt : null;
      return { kind: "refused", message: answerLost(e) ? "Connection lost. Try again: no duplicate will be created." : refusal(e) };
    } finally {
      busy.current = false;
      refreshAccess(client);
    }
  };
}

// ---------------------------------------------------------------- forms

const roleHints: [Role, string][] = [
  ["viewer", "Read-only access"],
  ["operator", "Attaches, configures, upgrades and detaches clusters. Close to cluster-admin where management is on."],
  ["admin", "Full access, including users and the audit log. All clusters only."],
];

/** What a grant will give, in one sentence, before it is sent. */
export function grantSentence(who: string, role: Role, where: Where, matching: number | undefined, names: Map<string, string> | undefined): string {
  let on = "all clusters, including ones attached later";
  if (where.scope === "clusters") {
    on = where.ids.map((id) => names?.get(id) ?? id).join(", ");
  } else if (where.scope === "labels") {
    const parsed = parseLabels(where.labels);
    const l = "labels" in parsed ? labelsText(parsed.labels) : where.labels;
    on = `clusters with ${l}${matching === undefined ? "" : ` (${matching} now)`}`;
  }
  return `${who} gets ${role} on ${on}.`;
}

/**
 * A new grant: who, then role, then where, and a sentence of what it gives
 * before the button. A person may be fixed (a user's page); a cluster may be
 * chosen beforehand (a cluster's Access tab).
 */
export function NewGrant(p: { person?: { id: string; name: string }; cluster?: string; onDone(): void; onKeep(keep: string): void }) {
  const ids = { role: useId() };
  const create = useCreate();
  const names = useClusterNames();
  const { users } = useAllUsers();
  const [role, setRole] = useState<Role>("viewer");
  const [where, setWhere] = useState<Where>(p.cluster ? { scope: "clusters", ids: [p.cluster], labels: "" } : { scope: "fleet", ids: [], labels: "" });
  const [kind, setKind] = useState<"group" | "user">("group");
  const [text, setText] = useState("");
  const [userId, setUserId] = useState("");
  const [error, setError] = useState("");
  const subject: Subject | null = p.person
    ? { kind: "user", id: p.person.id }
    : kind === "group"
      ? text.trim()
        ? { kind: "group", id: text.trim() }
        : null
      : userId
        ? { kind: "user", id: userId }
        : null;
  // Admin is granted on all clusters only: the hub refuses it anywhere else.
  const w: Where = role === "admin" ? { scope: "fleet", ids: [], labels: "" } : where;
  const parsed = w.scope === "labels" ? parseLabels(w.labels) : undefined;
  const labels = parsed && "labels" in parsed ? parsed.labels : undefined;
  const matching = useMatching(labels);
  const why = !subject
    ? kind === "group"
      ? "Enter a group name."
      : "Select a user."
    : w.scope === "clusters" && w.ids.length === 0
      ? "Select at least one cluster."
      : parsed && "error" in parsed
        ? parsed.error
        : "";
  const submit = async (e: FormEvent) => {
    e.preventDefault();
    if (why || !subject) {
      setError(why);
      return;
    }
    const body: RoleBindingCreate = { subject, role, scope: w.scope, clusterIds: w.scope === "clusters" ? w.ids : [] };
    if (labels) {
      body.clusterLabels = labels;
    }
    const r = await create(body);
    if (r.kind === "busy") {
      return;
    }
    setError(r.kind === "refused" ? r.message : "");
    if (r.kind === "done") {
      p.onDone();
    }
  };
  // A person is named with the e-mail address the hub has for them: a name
  // alone may read as a role ("viewer gets viewer").
  const picked = kind === "user" && userId ? users?.get(userId) : undefined;
  const email = picked?.email && picked.email !== text.trim() ? ` (${picked.email})` : "";
  const who = p.person ? p.person.name : subject ? (kind === "group" ? `Group ${subject.id}` : `User ${text.trim()}${email}`) : "";
  const count = matching.data ? matching.data.items.length : undefined;
  const { onKeep } = p;
  const keep = text.trim() || where.labels.trim() || where.ids.some((id) => id !== p.cluster) ? KEEP_TYPED : "";
  useEffect(() => onKeep(keep), [keep, onKeep]);
  return (
    <form
      className="newgrant"
      aria-label={p.person ? `Assign role to ${p.person.name}` : "Assign role"}
      onSubmit={(e) => void submit(e)}
      onKeyDown={formKeys}
    >
      <div className="add">
        {!p.person && (
          <fieldset className="f">
            <legend>Assign to</legend>
            <div className="seg2">
              {(["group", "user"] as const).map((k) => (
                <label key={k}>
                  <input type="radio" name={`${ids.role}-k`} checked={kind === k} onChange={() => {
                      // Another kind is another field: nothing typed or chosen for the first carries over.
                      setKind(k);
                      setText("");
                      setUserId("");
                    }}
                  />
                  {k === "group" ? "Group" : "User"}
                </label>
              ))}
            </div>
            {kind === "group" ? <GroupField text={text} onText={setText} autoFocus /> : <PersonField text={text} onText={setText} onPick={(id) => {
              setUserId(id);
              // A person chosen answers "Select a user".
              if (id) {
                setError("");
              }
            }} autoFocus />}
          </fieldset>
        )}
        <fieldset className="f radios" id={ids.role}>
          <legend>Role</legend>
          {roleHints.map(([r, hint], i) => (
            <label key={r}>
              <input type="radio" name={ids.role} checked={role === r} onChange={() => setRole(r)} autoFocus={Boolean(p.person) && i === 0} />
              <span>
                <span data-row>{r}</span>
                <small>{hint}</small>
              </span>
            </label>
          ))}
        </fieldset>
        {role !== "admin" && <ScopeFields where={where} onChange={setWhere} />}
      </div>
      <p className="sum" role="status">
        {!why && grantSentence(who, role, w, w.scope === "labels" ? count : undefined, names)}
      </p>
      <p className="ferr" role="status">
        {error}
      </p>
      <div className="acts">
        <span className="sp" />
        <button type="button" className="btn" onClick={p.onDone}>
          Cancel
        </button>
        <button type="submit" className="btn primary" aria-keyshortcuts="Control+Enter">
          Assign role
        </button>
      </div>
    </form>
  );
}

/** Give access, as one side panel: from the Access screen, a cluster's Access tab, or a user's page. */
export function GiveAccess(p: { person?: { id: string; name: string }; cluster?: string; onClose(): void }) {
  const [keep, setKeep] = useState("");
  return (
    <Dialog title={p.person ? `Assign role to ${p.person.name}` : "Assign role"} panel onClose={p.onClose} keep={keep}>
      <NewGrant person={p.person} cluster={p.cluster} onDone={p.onClose} onKeep={setKeep} />
    </Dialog>
  );
}

/** A group or a person added to a card: the card gives role and scope. */
export function AddLine(p: { card: Card; kind: "group" | "user"; onDone(): void }) {
  const create = useCreate();
  const [text, setText] = useState("");
  const [userId, setUserId] = useState("");
  const [error, setError] = useState("");
  const submit = async (e: FormEvent) => {
    e.preventDefault();
    const id = p.kind === "group" ? text.trim() : userId;
    if (!id) {
      setError(p.kind === "group" ? "Enter a group name." : "Select a user.");
      return;
    }
    // A card of labels gives its labels too: the card's text was made from them.
    const parsed = p.card.scope === "labels" ? parseLabels(p.card.labels) : undefined;
    const r = await create({
      subject: { kind: p.kind, id },
      role: p.card.role,
      scope: p.card.scope,
      clusterIds: p.card.clusterIds,
      ...(parsed && "labels" in parsed ? { clusterLabels: parsed.labels } : {}),
    });
    if (r.kind === "busy") {
      return;
    }
    setError(r.kind === "refused" ? r.message : "");
    if (r.kind === "done") {
      p.onDone();
    }
  };
  return (
    <form
      className="add"
      aria-label={p.kind === "group" ? "Add group" : "Add user"}
      onSubmit={(e) => void submit(e)}
      onKeyDown={(e) => {
        if (e.key === "Escape" && !e.defaultPrevented) {
          e.preventDefault();
          p.onDone();
        }
      }}
    >
      {p.kind === "group" ? <GroupField text={text} onText={setText} autoFocus /> : <PersonField text={text} onText={setText} onPick={(id) => {
              setUserId(id);
              // A person chosen answers "Select a user".
              if (id) {
                setError("");
              }
            }} autoFocus />}
      <p className="ferr" role="status">
        {error}
      </p>
      <div className="seg">
        <button type="submit" className="btn sm primary">
          Add
        </button>
        <button type="button" className="btn sm" onClick={p.onDone}>
          Cancel
        </button>
      </div>
    </form>
  );
}

/** Saves a binding's new role and scope, against the version that was read. */
export async function replaceBinding(b: RoleBinding, role: Role, scope: Scope, clusterIds: string[], labels?: string) {
  const parsed = scope === "labels" ? parseLabels(labels ?? labelsText(b.clusterLabels)) : undefined;
  if (parsed && "error" in parsed) {
    throw new ApiError(422, { detail: parsed.error } as never);
  }
  const body = { role, scope, clusterIds: scope === "clusters" ? clusterIds : [], ...(parsed ? { clusterLabels: parsed.labels } : {}) };
  await replaceRoleBinding(b.id, body, { headers: { "If-Match": `"${b.etag}"` } });
}

/** The warning when the caller's own admin of the fleet would go. */
export const OWN_ADMIN = "You lose admin access, including this page, unless another role assignment grants it.";

/** The warning when the caller narrows a binding of their own. */
export const OWN_NARROWED = "This role applies to you. The change reduces your access immediately.";

/** Whether saving this role and scope takes the caller's own admin of the fleet away. */
export function losesOwnAdmin(b: RoleBinding, me: Caller | undefined, role: Role, scope: Scope): boolean {
  return isOwn(b, me) && b.role === "admin" && b.scope === "fleet" && !(role === "admin" && scope === "fleet");
}

const roleRank: Record<string, number> = { viewer: 0, operator: 1, admin: 2 };

/** Whether a binding of the caller's own (by user or by group) gives less after this change: a lower role, or fewer clusters. */
export function narrowsOwn(b: RoleBinding, me: Caller | undefined, role: Role, scope: Scope, ids: string[]): boolean {
  if (!isOwn(b, me)) {
    return false;
  }
  const lower = (roleRank[role] ?? -1) < (roleRank[b.role] ?? -1);
  const fewer = b.scope === "fleet" ? scope === "clusters" : scope === "clusters" && b.clusterIds.some((id) => !ids.includes(id));
  return lower || fewer;
}

/**
 * Saving a binding's role and scope, one request at a time, against the
 * version read. When a binding of the caller's own would give less, it asks
 * first, as a removal does (strongly for their own admin of the fleet):
 * `question` is that dialog, to be rendered.
 */
export function useSaveBinding(b: RoleBinding, onSaved: () => void) {
  const client = useQueryClient();
  const me = useMe();
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const [asking, setAsking] = useState<{ role: Role; scope: Scope; ids: string[]; labels?: string } | null>(null);
  const inFlight = useRef(false);
  const send = async (role: Role, scope: Scope, ids: string[], labels?: string) => {
    if (inFlight.current) {
      return;
    }
    inFlight.current = true;
    setBusy(true);
    setError("");
    try {
      await replaceBinding(b, role, scope, ids, labels);
      onSaved();
    } catch (err) {
      setError(refusal(err));
    } finally {
      inFlight.current = false;
      setBusy(false);
      refreshAccess(client);
    }
  };
  const save = (role: Role, scope: Scope, ids: string[], labels?: string) => {
    if (scope === "clusters" && ids.length === 0) {
      setError("Select at least one cluster.");
      return;
    }
    if (narrowsOwn(b, me, role, scope, ids)) {
      setAsking({ role, scope, ids, labels });
      return;
    }
    void send(role, scope, ids, labels);
  };
  const strong = asking !== null && losesOwnAdmin(b, me, asking.role, asking.scope);
  const question = asking && (
    <Confirm
      title={"Reduce your own access?"}
      text={strong ? OWN_ADMIN : OWN_NARROWED}
      action="Reduce access"
      onCancel={() => setAsking(null)}
      onConfirm={async () => {
        await replaceBinding(b, asking.role, asking.scope, asking.ids, asking.labels);
        refreshAccess(client);
        setAsking(null);
        onSaved();
      }}
    />
  );
  return { save, error, busy, question };
}

/** A binding's role and scope changed in its card; the line then moves to its new card. */
export function ChangeLine(p: { b: RoleBinding; who: string; onDone(): void }) {
  const roleId = useId();
  const [role, setRole] = useState<Role>(p.b.role);
  const [scope, setScope] = useState<Where>({ scope: p.b.scope, ids: [...p.b.clusterIds], labels: labelsText(p.b.clusterLabels) });
  const { save, error, busy, question } = useSaveBinding(p.b, p.onDone);
  const submit = (e: FormEvent) => {
    e.preventDefault();
    save(role, scope.scope, scope.ids, scope.labels);
  };
  return (
    <form
      className="add"
      aria-label="Edit role assignment"
      onSubmit={submit}
      onKeyDown={(e) => {
        formKeys(e);
        if (e.key === "Escape" && !e.defaultPrevented) {
          e.preventDefault();
          p.onDone();
        }
      }}
    >
      <p className="fhint">
        Role and scope of <span data-row>{p.who}</span>
      </p>
      <div className="f">
        <label htmlFor={roleId}>Role</label>
        <Choice id={roleId} value={role} options={ROLES} onChange={(v) => setRole(v as Role)} autoFocus />
      </div>
      <ScopeFields where={scope} onChange={setScope} />
      <p className="ferr" role="status">
        {error}
      </p>
      <div className="seg">
        <button type="submit" className="btn sm primary" disabled={busy}>
          Save
        </button>
        <button type="button" className="btn sm" onClick={p.onDone}>
          Cancel
        </button>
      </div>
      {question}
    </form>
  );
}

/** Whether a binding is the caller's own: theirs by user, or one of their groups'. */
export function isOwn(b: RoleBinding, me: Caller | undefined): boolean {
  if (!me) {
    return false;
  }
  return b.subject.kind === "user" ? b.subject.id === me.userId : (me.person?.groups ?? []).includes(b.subject.id);
}

/** The question before a binding goes: what goes, what stays, and a warning when it is the caller's own. */
export function RemoveBinding(p: { b: RoleBinding; who: string; stays: ReactNode; onClose(): void }) {
  const client = useQueryClient();
  const me = useMe();
  const own = isOwn(p.b, me);
  const ownAdmin = own && p.b.role === "admin" && p.b.scope === "fleet";
  return (
    <Confirm
      title={`Remove ${p.b.role} from ${p.who}?`}
      text={
        ownAdmin
          ? OWN_ADMIN
          : own
            ? "This role applies to you. You lose what it grants immediately, unless another role assignment grants it."
            : ""
      }
      action="Remove"
      onCancel={p.onClose}
      onConfirm={async () => {
        await deleteRoleBinding(p.b.id);
        refreshAccess(client);
        p.onClose();
      }}
    >
      <Facts
        items={[
          [
            "Removed",
            <>
              <span data-row>{p.b.role}</span> <OnWhere scope={p.b.scope} ids={p.b.clusterIds} labels={p.b.clusterLabels} />
            </>,
          ],
          ["Kept", p.stays],
        ]}
      />
    </Confirm>
  );
}

/**
 * What stays of a person's access when one binding goes: their other own
 * bindings and their groups that hold bindings. `person` is the user as read,
 * or undefined when they were not read (the read failed, is loading, or
 * stopped at its bound): what their groups give is then not known.
 */
export function staysFor(b: RoleBinding, person: User | undefined, all: RoleBinding[]): ReactNode {
  if (b.subject.kind === "group") {
    return "Members' direct roles and roles from other groups";
  }
  const u = person;
  const held = new Set(all.filter((x) => x.subject.kind === "group").map((x) => x.subject.id));
  const through = (u?.groups ?? []).filter((g) => held.has(g));
  const others = all.filter((x) => x.id !== b.id && x.subject.kind === "user" && x.subject.id === b.subject.id).length;
  const parts: ReactNode[] = [];
  if (u?.bootstrapAdmin && !u.disabled) {
    parts.push("admin (bootstrap admin)");
  }
  if (others > 0) {
    parts.push(`${others} other direct ${others === 1 ? "role" : "roles"}`);
  }
  if (!u) {
    parts.push("roles from groups unknown");
  } else if (u.disabled) {
    parts.push("no access while disabled");
  } else if (through.length > 0) {
    parts.push(
      <span key="g">
        roles from <span data-row>{through.join(", ")}</span>
      </span>,
    );
  } else {
    parts.push("no roles from groups");
  }
  return parts.map((x, i) => (
    <span key={i}>
      {i > 0 && "; "}
      {x}
    </span>
  ));
}

// ---------------------------------------------------------------- keys and groups

export { useScreenKey } from "../shell/keys";

/** What to change at the provider, for a claim that gave no groups (ADR 0050's states). */
const claimFix: Record<string, string> = {
  absent: "Add the groups claim to this client's ID token in the identity provider.",
  distributed: "Send the groups in the ID token. Groups sent by reference are not supported.",
  malformed: "Send the groups claim as a list of names.",
};

/** The claim's state beside its name. */
const claimWord: Record<string, string> = { present: "Present", absent: "Missing", distributed: "Not supported", malformed: "Invalid" };

/** The state of the claim in a word or two, for a state line; empty when it is present. */
export function claimWarning(claim: GroupsClaimState | undefined): string {
  return claim === undefined || claim === "present" ? "" : claim === "absent" ? "Groups claim missing" : claim === "distributed" ? "Groups claim not supported" : "Groups claim invalid";
}

/** A person's groups as the hub took them at the last sign-in. */
export function GroupsTable(p: { claim: GroupsClaimState | undefined; groups: readonly string[]; leftOut: number | undefined }) {
  const rows: [ReactNode, ReactNode][] = [
    ["Groups claim", p.claim ? <Status tone={p.claim === "present" ? "ok" : "warn"} word={claimWord[p.claim] ?? p.claim} /> : "—"],
  ];
  const fix = p.claim ? claimFix[p.claim] : undefined;
  if (fix) {
    rows.push(["Fix", fix]);
  }
  rows.push(["Groups", p.groups.length ? <span data-row>{p.groups.join(", ")}</span> : "—"]);
  if (p.leftOut) {
    rows.push(["Ignored groups", <span data-row title="Names that are empty, too long, not text, or over the limit">{p.leftOut}</span>]);
  }
  return <Rows label="Groups" rows={rows} />;
}
