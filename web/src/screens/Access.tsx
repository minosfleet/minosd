// Who may see what, and what was done. An admin of the whole fleet sees
// six tabs, each with its own address: who reaches a cluster (by cluster),
// what a person or a group reaches (by people and groups), every grant as
// cards by role and scope (changed and removed there), users, the hub's
// tokens and the audit log. Access is given in one side panel. Anyone else sees their own access, as GET /me tells it,
// and their tokens: the hub lets only a fleet admin read others' access.
// A token's value is shown once, when it is issued (ui/ShownOnce), and
// never again.

import { useQuery } from "@tanstack/react-query";
import { lazy, Suspense } from "react";
import { NavLink, useLocation } from "react-router";

import { useTabKeys } from "../shell/keys";
import { meQuery } from "../shell/session";
import { PageHeader } from "../ui/page";
import "../styles/access.css";

// The cards of role bindings and a person's own access are a chunk of their
// own, loaded when one of those tabs is first shown.
const Bindings = lazy(() => import("./AccessCards"));
const MyAccess = lazy(() => import("./AccessCards").then((m) => ({ default: m.MyAccess })));
// The tables (users, tokens, audit log) are one more chunk.
const Users = lazy(() => import("./AccessLists").then((m) => ({ default: m.Users })));
const Tokens = lazy(() => import("./AccessLists").then((m) => ({ default: m.Tokens })));
const Audit = lazy(() => import("./AccessLists").then((m) => ({ default: m.Audit })));
// The two views of who reaches what are one more chunk.
const ByCluster = lazy(() => import("./AccessViews").then((m) => ({ default: m.ByCluster })));
const ByPeople = lazy(() => import("./AccessViews").then((m) => ({ default: m.ByPeople })));

const adminTabs = [
  { slug: "", title: "By cluster" },
  { slug: "people", title: "By user or group" },
  { slug: "bindings", title: "Role assignments" },
  { slug: "users", title: "Users" },
  { slug: "tokens", title: "API tokens" },
  { slug: "audit", title: "Audit log" },
] as const;

/** For everyone else: what the hub lets them read. */
const ownTabs = [
  { slug: "", title: "My access" },
  { slug: "tokens", title: "API tokens" },
] as const;

export default function Access() {
  const me = useQuery(meQuery()).data;
  // Only an admin of the whole fleet may read others' access.
  const admin = Boolean(me?.grants.some((g) => g.role === "admin" && g.scope === "fleet"));
  const tabs: readonly { slug: string; title: string }[] = admin ? adminTabs : ownTabs;
  const { pathname } = useLocation();
  const slug = pathname.split("/")[2] ?? "";
  const current = Math.max(0, tabs.findIndex((t) => t.slug === slug));
  useTabKeys(
    tabs.map((t) => (t.slug ? `/access/${t.slug}` : "/access")),
    current,
  );
  if (!me) {
    return null;
  }
  const shown = tabs[current]?.slug ?? "";
  return (
    <>
      <PageHeader title="Access" />
      <nav className="tabs acc-tabs" aria-label="Access sections">
        {tabs.map((t, i) => (
          <NavLink
            key={t.slug}
            to={t.slug ? `/access/${t.slug}` : "/access"}
            end
            aria-keyshortcuts={String(i + 1)}
            title={`Press ${i + 1}`}
            // An address of a tab this person does not have shows the first.
            {...(i === current ? { "aria-current": "page" as const } : {})}
          >
            {t.title}
          </NavLink>
        ))}
      </nav>
      <div className="access">
      <Suspense fallback={null}>
        {admin ? (
          <>
            {shown === "" && <ByCluster />}
            {shown === "people" && <ByPeople />}
            {shown === "bindings" && <Bindings />}
            {shown === "users" && <Users />}
            {shown === "tokens" && <Tokens />}
            {shown === "audit" && <Audit />}
          </>
        ) : shown === "tokens" ? (
          <Tokens />
        ) : (
          <MyAccess me={me} />
        )}
      </Suspense>
      </div>
    </>
  );
}

