// The role bindings tab for an admin of the fleet, as cards by role and
// scope, and a viewer's or an operator's own access. Loaded on demand by the
// access screen when one of these tabs is first shown.

import { useMemo, useState, type KeyboardEvent } from "react";
import { Link } from "react-router";

import { ApiError } from "../api/fetcher";
import type { Caller, RoleBinding } from "../api/gen/minosd.schemas";
import { parseBindingFilter } from "../lib/filters";
import { Icon } from "../shell/icons";
import { useListKeys } from "../shell/keys";
import {
  AddLine,
  BOUND,
  cardsOf,
  ChangeLine,
  GrantHead,
  GroupsTable,
  GiveAccess,
  RemoveBinding,
  staysFor,
  useAllBindings,
  useAllUsers,
  useScreenKey,
  useSeenGroups,
  userName,
  type Card,
} from "../ui/access";
import { Rows } from "../ui/bits";
import { FilterBar, NoMatch, useParsedFilter } from "../ui/filter";
import { useClusterNames, useClusterNamesRead } from "../ui/names";
import "../styles/access.css";

type Open = { card: string; what: "group" | "user" } | { card: string; what: "change"; line: string };

/**
 * The bindings as cards, one per role and scope, each listing its groups
 * and people. The server filters; the console groups what it read.
 */
export default function Bindings() {
  const { filter, params, error, enabled } = useParsedFilter(parseBindingFilter);
  const q = useAllBindings(params, enabled);
  const { users } = useAllUsers();
  const seen = useSeenGroups();
  const names = useClusterNames();
  const namesRead = useClusterNamesRead();
  const [adding, setAdding] = useState(false);
  const [open, setOpen] = useState<Open | null>(null);
  const [removing, setRemoving] = useState<RoleBinding | null>(null);
  const all = useMemo(() => q.data?.items ?? [], [q.data]);
  // What stays after a removal, and who is admin of the fleet, come from every
  // binding, never from a filtered list: without a filter this is the same read.
  const whole = useAllBindings({});
  const complete = whole.data && !whole.data.capped ? whole.data.items : undefined;
  const cards = useMemo(() => cardsOf(all), [all]);
  // A card on some clusters names them in its heading. Drawn before the names
  // are read, the heading would hold the clusters' ids, wrap to more lines, and
  // move the card's lines up when the names arrive: such cards wait for them.
  const drawn = namesRead || cards.every((c) => c.scope === "fleet") ? cards : [];

  useScreenKey("n", () => setAdding(true));
  useListKeys({
    move(d) {
      const list = [...document.querySelectorAll<HTMLElement>("[data-card]")];
      const i = list.findIndex((c) => c.contains(document.activeElement));
      list[Math.max(0, Math.min(list.length - 1, i < 0 ? 0 : i + d))]?.focus();
    },
    open() {
      document.activeElement?.closest("[data-card]")?.querySelector<HTMLElement>("[data-line]")?.focus();
    },
  });

  const who = (b: RoleBinding) => (b.subject.kind === "group" ? b.subject.id : userName(users?.get(b.subject.id), b.subject.id));
  const where = (c: Card) =>
    c.scope === "fleet" ? "all clusters" : c.scope === "labels" ? `clusters with ${c.labels}` : c.clusterIds.map((id) => names?.get(id) ?? id).join(", ");
  const subjects = (kind: string) => new Set(all.filter((b) => b.subject.kind === kind).map((b) => b.subject.id)).size;
  const groups = subjects("group");
  const people = subjects("user");
  // The bootstrap admin is admin of the fleet by the hub's setting, not by a
  // binding: counted once, unless a binding of their own counts them already.
  const boot = users && [...users.values()].find((u) => u.bootstrapAdmin);
  const bootCounted = boot !== undefined && complete?.some((b) => b.subject.kind === "user" && b.subject.id === boot.id && b.role === "admin" && b.scope === "fleet");
  const fleetAdmins = complete && complete.filter((b) => b.role === "admin" && b.scope === "fleet" && !b.notInEffect).length + (boot && !bootCounted ? 1 : 0);

  const cardKeys = (c: Card) => (e: KeyboardEvent<HTMLElement>) => {
    const t = e.target as HTMLElement;
    if (t.closest("form, input, select, textarea") || e.ctrlKey || e.metaKey || e.altKey) {
      return;
    }
    const lines = [...e.currentTarget.querySelectorAll<HTMLElement>("[data-line]")];
    const li = t.closest<HTMLElement>("[data-line]");
    const b = li ? c.lines.find((x) => x.id === li.dataset.line) : undefined;
    if (e.key === "ArrowDown" || e.key === "ArrowUp") {
      e.preventDefault();
      const i = li ? lines.indexOf(li) : -1;
      const n = i + (e.key === "ArrowDown" ? 1 : -1);
      if (n < 0) {
        e.currentTarget.focus();
      } else {
        lines[Math.min(n, lines.length - 1)]?.focus();
      }
    } else if (e.key === "g" || e.key === "p") {
      e.preventDefault();
      setOpen({ card: c.key, what: e.key === "g" ? "group" : "user" });
    } else if (b && t === li && e.key === "Enter") {
      e.preventDefault();
      setOpen({ card: c.key, what: "change", line: b.id });
    } else if (b && (e.key === "Delete" || e.key === "Backspace")) {
      e.preventDefault();
      setRemoving(b);
    }
  };

  return (
    <>
      <p className="stl">
        <b>
          <span data-row>{all.length}</span> {all.length === 1 ? "binding" : "bindings"}
        </b>
        <span>
          <span data-row>{groups}</span> {groups === 1 ? "group" : "groups"}, <span data-row>{people}</span> {people === 1 ? "person" : "people"}
        </span>
        {fleetAdmins !== undefined && (
          <span>
            <span data-row>{fleetAdmins}</span> {fleetAdmins === 1 ? "admin" : "admins"} of the fleet{boot && ", the bootstrap admin among them"}
          </span>
        )}
      </p>
      <div className="panel fpanel">
      <FilterBar
        label="Filter access"
        placeholder="name, role:admin, group:ops"
        filter={filter}
        error={error}
        loaded={q.data ? { n: all.length, more: q.data.capped } : null}
      >
        <button type="button" className="btn primary" onClick={() => setAdding(true)} aria-keyshortcuts="n">
          Add access <kbd aria-hidden="true">N</kbd>
        </button>
      </FilterBar>
      </div>
      {q.data?.capped && <p className="note">The first {BOUND.toLocaleString("en")} bindings are shown: filter to see others.</p>}
      {adding && <GiveAccess onClose={() => setAdding(false)} />}
      {q.isError && <p className="ferr">Not read: {q.error instanceof ApiError ? q.error.message : "the hub did not answer"}</p>}
      {q.data && cards.length === 0 && <p className="note">{filter.q ? <NoMatch things="bindings" filter={filter} /> : "No binding gives access yet: only the hub's bootstrap admin signs in with a role. Give a group or a person access to let others in."}</p>}
      <div className="cards">
        {drawn.map((c) => {
          const label = `${c.role} on ${where(c)}`;
          const here = open?.card === c.key ? open : null;
          const changing = here?.what === "change" ? c.lines.find((b) => b.id === here.line) : undefined;
          return (
            <section key={c.key} className="gcard" data-card tabIndex={0} aria-label={label} onKeyDown={cardKeys(c)}>
              <h2>
                <GrantHead g={c} />
                {c.lines.some((b) => b.notInEffect) && <span className="tag warn">not in effect: admin is for all clusters only</span>}
              </h2>
              <ul>
                {c.lines.map((b) => {
                  const name = who(b);
                  return (
                    <li
                      key={b.id}
                      data-line={b.id}
                      tabIndex={-1}
                      className={changing?.id === b.id ? "on" : undefined}
                      onClick={(e) => {
                        if (!(e.target as Element).closest("a, button")) {
                          setOpen({ card: c.key, what: "change", line: b.id });
                        }
                      }}
                    >
                      <span className="k ico" title={b.subject.kind === "group" ? "group" : "person"}>
                        <Icon name={b.subject.kind === "group" ? "users" : "user"} />
                        <span className="vh">{b.subject.kind === "group" ? "group" : "person"}</span>
                      </span>
                      {b.subject.kind === "group" ? (
                        <span className="n mono" data-row title={name}>
                          {name}
                        </span>
                      ) : (
                        <Link className="n" data-row to={`/access/users/${b.subject.id}`}>
                          {name}
                        </Link>
                      )}
                      {b.subject.kind === "group" && seen && !seen.has(b.subject.id) && <span className="tag warn">not seen</span>}
                      <button type="button" className="x" aria-label={`Remove ${name}'s ${c.role}`} onClick={() => setRemoving(b)}>
                        <Icon name="x" />
                      </button>
                    </li>
                  );
                })}
              </ul>
              {changing && <ChangeLine b={changing} who={who(changing)} onDone={() => setOpen(null)} />}
              {here && here.what !== "change" && <AddLine card={c} kind={here.what} onDone={() => setOpen(null)} />}
              {!here && (
                <div className="acts">
                  <button type="button" className="btn sm" aria-keyshortcuts="g" onClick={() => setOpen({ card: c.key, what: "group" })}>
                    + group<span className="vh"> to {label}</span>
                  </button>
                  <button type="button" className="btn sm" aria-keyshortcuts="p" onClick={() => setOpen({ card: c.key, what: "user" })}>
                    + person<span className="vh"> to {label}</span>
                  </button>
                </div>
              )}
            </section>
          );
        })}
      </div>
      {removing && <RemoveBinding b={removing} who={who(removing)} stays={complete ? staysFor(removing, removing.subject.kind === "user" ? users?.get(removing.subject.id) : undefined, complete) : filter.q ? "not known while a filter is on" : "not known: more bindings than are read"} onClose={() => setRemoving(null)} />}
    </>
  );
}

// ---------------------------------------------------------------- my access

/** A viewer's or an operator's own access, from GET /me: the hub shows them no one else's. */
export function MyAccess({ me }: { me: Caller }) {
  const p = me.person;
  return (
    <>
      <p className="stl">
        <b>{me.grants[0] && <GrantHead g={me.grants[0]} />}</b>
        <span>Only an admin of the whole fleet sees and changes who has access.</span>
      </p>
      <div className="two">
        <section className="panel" aria-label="Identity">
          <h2>Identity</h2>
          <Rows
            label="Identity"
            rows={
              p
                ? [
                    ["Email", <span data-row>{p.email ?? "—"}</span>],
                    ["Issuer", <span className="mono" data-row>{p.issuer}</span>],
                    ["Subject", <span className="mono" data-row>{p.subject}</span>],
                  ]
                : [["Token", <span data-row>{me.issued?.description ?? me.userId}</span>]]
            }
          />
        </section>
        {p && (
          <section className="panel" aria-label="Groups">
            <h2>Groups</h2>
            <GroupsTable claim={p.groupsClaim} groups={p.groups} leftOut={p.groupsLeftOut} />
          </section>
        )}
      </div>
      <div className="cards spaced">
        {me.grants.map((g, i) => (
          <section key={i} className="gcard" aria-label={`${g.role} ${g.scope === "fleet" ? "on all clusters" : "on chosen clusters"}`}>
            <h2>
              <GrantHead g={g} />
            </h2>
          </section>
        ))}
      </div>
    </>
  );
}

