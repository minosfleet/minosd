// Managing access in the console: the role bindings as cards by role and
// scope, what each action sends to the hub, the warnings it gives, and what
// someone who is not a fleet admin sees and asks for.

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { MemoryRouter, Route, Routes } from "react-router";
import { afterEach, beforeAll, describe, expect, it, vi } from "vitest";

import Access from "./Access";
import AccessUser from "./AccessUser";
import type { Caller } from "../api/gen/minosd.schemas";
import { cardsOf } from "../ui/access";

const api = "/api/v1alpha1";
const now = "2026-11-24T10:00:00Z";

const admin: Caller = {
  kind: "user",
  userId: "us-9",
  person: { issuer: "urn:example:idp", subject: "s-9", email: "robin@example.org", groups: ["ops"], groupsClaim: "present", groupsLeftOut: 0 },
  grants: [{ role: "admin", scope: "fleet", clusterIds: [] }],
  expiresAt: now,
};
const operator: Caller = { ...admin, grants: [{ role: "operator", scope: "fleet", clusterIds: [] }] };

const user = (id: string, name: string, groups: string[], disabled = false, bootstrapAdmin = false) => ({
  id,
  issuer: "urn:example:idp",
  subject: `s-${id}`,
  displayName: name,
  disabled,
  createdAt: now,
  lastSignInAt: now,
  groups,
  groupsClaim: "present",
  groupsLeftOut: 0,
  bootstrapAdmin,
  etag: `e-${id}`,
});
const binding = (id: string, kind: string, sid: string, role: string, clusterIds: string[] = []) => ({
  id,
  subject: { kind, id: sid },
  role,
  scope: clusterIds.length ? "clusters" : "fleet",
  clusterIds,
  createdAt: now,
  etag: `e-${id}`,
  // As the hub says it: admin on chosen clusters grants nothing.
  ...(role === "admin" && clusterIds.length ? { notInEffect: "adminOnClusters" } : {}),
});

/** A user as the hub reads them: what they hold now, from where, by the hub's rule. */
function withAccess(u: ReturnType<typeof user>) {
  if (u.disabled) return { ...u, access: [] };
  const access = [
    ...(u.bootstrapAdmin ? [{ role: "admin", scope: "fleet", clusterIds: [], source: "bootstrap" }] : []),
    ...bindings
      .filter((b) => !b.notInEffect && ((b.subject.kind === "user" && b.subject.id === u.id) || (b.subject.kind === "group" && u.groups.includes(b.subject.id))))
      .map((b) => ({ role: b.role, scope: b.scope, clusterIds: b.clusterIds, source: b.subject.kind, roleBindingId: b.id, ...(b.subject.kind === "group" ? { group: b.subject.id } : {}) })),
  ];
  return { ...u, access };
}

let me: Caller = admin;
let users = [user("us-1", "Dana Kim", ["/eng/dev"]), user("us-2", "Alex Morgan", [])];
const startBindings = () => [
  binding("rb-1", "group", "ops", "admin"),
  binding("rb-2", "user", "us-2", "admin"),
  binding("rb-3", "group", "/eng/dev", "operator", ["cl-a"]),
  binding("rb-4", "user", "us-1", "viewer"),
  binding("rb-5", "group", "never-seen", "viewer"),
];
let bindings = startBindings();
const auditEvents = [
  {
    id: "au-1",
    time: now,
    actor: { kind: "user", id: "us-2", name: "Alex Morgan" },
    action: "deleteHeldPod",
    resource: { type: "upgrade-requests", id: "ur-1" },
    outcome: "success",
    status: 200,
    sourceAddress: "198.51.100.7",
    reason: "pod db/pg-2 on worker-2, picked to be deleted past its disruption budget",
  },
];
const groups = [
  // The hub sorts by users, most first: a longer name may come before an exact one.
  { name: "ops-admins", users: 2, lastSignInAt: now },
  { name: "ops", users: 1, lastSignInAt: now },
  { name: "/eng/dev", users: 1, lastSignInAt: now },
  { name: "/eng/qa", users: 3, lastSignInAt: now },
];

interface Sent {
  method: string;
  path: string;
  headers: Headers;
  body: unknown;
}
/** How the stand-in answers the read of users and of bindings. */
let usersRead: "ok" | "fail" | "capped" = "ok";
let bindingsRead: "ok" | "fail" = "ok";
let sent: Sent[] = [];
let answer: (s: Sent) => Response | Promise<Response> = () => json(200, {});

function json(status: number, body: unknown): Response {
  return new Response(status === 204 ? null : JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
}

function hub() {
  vi.stubGlobal(
    "fetch",
    vi.fn(async (url: string | URL | Request, init?: RequestInit) => {
      const u = new URL(String(url), location.origin);
      const s: Sent = { method: init?.method ?? "GET", path: u.pathname, headers: new Headers(init?.headers), body: init?.body ? JSON.parse(String(init.body)) : undefined };
      sent.push(s);
      if (s.method !== "GET") return answer(s);
      if (s.path === `${api}/me`) return json(200, me);
      if (s.path === `${api}/role-bindings`) {
        if (bindingsRead === "fail") return json(500, { title: "Internal Server Error", status: 500 });
        const roles = u.searchParams.getAll("role");
        return json(200, { items: bindings.filter((b) => !roles.length || roles.includes(b.role)) });
      }
      if (s.path === `${api}/users`) {
        if (usersRead === "fail") return json(500, { title: "Internal Server Error", status: 500 });
        // Past the bound: pages of others, and always more.
        if (usersRead === "capped") return json(200, { items: Array.from({ length: 200 }, (_, i) => withAccess(user(`us-x${u.searchParams.get("cursor") ?? ""}-${i}`, `Other ${i}`, []))), nextCursor: `c${sent.length}` });
        return json(200, { items: users.map(withAccess) });
      }
      if (s.path.startsWith(`${api}/users/`)) {
        const found = users.find((x) => s.path.endsWith(x.id));
        return json(200, found && withAccess(found));
      }
      if (s.path === `${api}/groups`) {
        const prefix = u.searchParams.get("namePrefix") ?? "";
        return json(200, { items: groups.filter((g) => g.name.startsWith(prefix)) });
      }
      if (s.path === `${api}/clusters`) return json(200, { items: [{ id: "cl-a", name: "alpha" }, { id: "cl-b", name: "beta" }] });
      if (s.path === `${api}/audit-events`) return json(200, { items: auditEvents });
      return json(200, { items: [] });
    }),
  );
}

let client: QueryClient;
/** The live stream says the bindings changed: they are read again. */
const bindingsChanged = () => act(async () => void (await client.invalidateQueries({ predicate: (q) => String(q.queryKey[0]).startsWith(`${api}/role-bindings`) })));

function show(path: string) {
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[path]}>
        <Routes>
          <Route path="/access" element={<Access />} />
          <Route path="/access/bindings" element={<Access />} />
          <Route path="/access/tokens" element={<Access />} />
          <Route path="/access/audit" element={<Access />} />
          <Route path="/access/users/:id" element={<AccessUser />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

const card = (name: string) => screen.findByRole("region", { name });
const writes = () => sent.filter((s) => s.method !== "GET");

// The access screen loads its tabs on demand. The first import of a tab's
// module is transformed and evaluated while the test waits; under load that
// took longer than a find's one second, and the tab was still the empty
// Suspense fallback. The modules are loaded here, before any test waits.
beforeAll(async () => {
  await Promise.all([import("./AccessCards"), import("./AccessLists"), import("./AccessViews")]);
});

afterEach(() => {
  vi.unstubAllGlobals();
  bindings = startBindings();
  me = admin;
  users = [user("us-1", "Dana Kim", ["/eng/dev"]), user("us-2", "Alex Morgan", [])];
  sent = [];
  answer = () => json(200, {});
  usersRead = "ok";
  bindingsRead = "ok";
});

describe("cards by role and scope", () => {
  it("groups bindings: admin first, all clusters before chosen ones, groups before people", () => {
    const cards = cardsOf([
      binding("a", "user", "u", "viewer"),
      binding("b", "user", "u", "admin"),
      binding("c", "group", "g", "admin"),
      binding("d", "group", "g", "operator", ["cl-b", "cl-a"]),
      binding("e", "user", "u", "operator", ["cl-a", "cl-b"]),
      binding("f", "user", "u", "operator"),
    ] as never);
    expect(cards.map((c) => c.key)).toEqual(["admin|fleet|", "operator|fleet|", "operator|clusters|cl-a,cl-b", "viewer|fleet|"]);
    expect(cards[0]!.lines.map((b) => b.id)).toEqual(["c", "b"]);
    expect(cards[2]!.lines.map((b) => b.id)).toEqual(["d", "e"]);
  });

  it("shows each card's groups and people by name, and marks a group no sign-in has sent", async () => {
    hub();
    show("/access/bindings");
    const a = await card("admin on all clusters");
    expect(within(a).getByText("ops")).toBeTruthy();
    await within(a).findByRole("link", { name: "Alex Morgan" });
    const v = await card("viewer on all clusters");
    await within(v).findByText("not seen");
    expect(within(v).getByText("never-seen").parentElement?.textContent).toContain("not seen");
    expect(await card("operator on alpha")).toBeTruthy();
  });

  it("adds a group to a card with the card's role and scope, and an idempotency key", async () => {
    hub();
    answer = (s) => json(201, { ...binding("rb-9", "group", "/eng/qa", "operator", ["cl-a"]), ...(s.body as object) });
    show("/access/bindings");
    const c = await card("operator on alpha");
    fireEvent.click(within(c).getByRole("button", { name: /^\+ group/ }));
    const field = within(c).getByRole("combobox", { name: "Group, as the provider sends it" });
    fireEvent.change(field, { target: { value: "/eng/q" } });
    await within(c).findByRole("option", { name: /\/eng\/qa/ });
    fireEvent.keyDown(field, { key: "ArrowDown" });
    fireEvent.keyDown(field, { key: "Enter" });
    expect((field as HTMLInputElement).value).toBe("/eng/qa");
    fireEvent.click(within(c).getByRole("button", { name: "Add" }));
    await waitFor(() => expect(writes()).toHaveLength(1));
    const w = writes()[0]!;
    expect(w.method).toBe("POST");
    expect(w.path).toBe(`${api}/role-bindings`);
    expect(w.body).toEqual({ subject: { kind: "group", id: "/eng/qa" }, role: "operator", scope: "clusters", clusterIds: ["cl-a"] });
    expect(w.headers.get("Idempotency-Key")).toMatch(/^[0-9a-f-]{36}$/);
  });

  it("warns, and does not refuse, a group never seen at a sign-in", async () => {
    hub();
    answer = () => json(201, binding("rb-9", "group", "platfrom", "viewer"));
    show("/access/bindings");
    fireEvent.click(await screen.findByRole("button", { name: /^Add access/ }));
    fireEvent.change(screen.getByRole("combobox", { name: "Group, as the provider sends it" }), { target: { value: "platfrom" } });
    await screen.findByText("No sign-in has sent this group. Names are compared exactly.");
    fireEvent.click(screen.getByRole("button", { name: "Give access" }));
    await waitFor(() => expect(writes()).toHaveLength(1));
    expect(writes()[0]!.body).toEqual({ subject: { kind: "group", id: "platfrom" }, role: "viewer", scope: "fleet", clusterIds: [] });
  });

  it("moves a line to another role with If-Match, and says so when someone changed it meanwhile", async () => {
    hub();
    answer = () => json(412, { title: "Precondition Failed", status: 412 });
    show("/access/bindings");
    const c = await card("viewer on all clusters");
    const line = (await within(c).findByRole("link", { name: "Dana Kim" })).closest("li")!;
    fireEvent.keyDown(line, { key: "Enter" });
    const form = within(c).getByRole("form", { name: "Change access" });
    fireEvent.change(within(form).getByLabelText("Role"), { target: { value: "operator" } });
    fireEvent.click(within(form).getByRole("button", { name: "Save" }));
    await within(form).findByText("Someone changed this meanwhile. Reload it and try again.");
    const w = writes()[0]!;
    expect(w.method).toBe("PUT");
    expect(w.path).toBe(`${api}/role-bindings/rb-4`);
    expect(w.headers.get("If-Match")).toBe('"e-rb-4"');
    expect(w.body).toEqual({ role: "operator", scope: "fleet", clusterIds: [] });
  });

  it("asks before a removal, naming what goes, and warns when the binding is the caller's own admin", async () => {
    hub();
    answer = () => json(204, null);
    show("/access/bindings");
    const a = await card("admin on all clusters");
    fireEvent.keyDown(within(a).getByText("ops").closest("li")!, { key: "Delete" });
    const d = await screen.findByRole("alertdialog", { name: "Remove ops's admin?" });
    expect(d.textContent).toContain("This is your own admin binding");
    expect(d.textContent).toContain("managing access");
    expect(writes()).toHaveLength(0);
    fireEvent.click(within(d).getByRole("button", { name: "Remove access" }));
    await waitFor(() => expect(writes()).toEqual([expect.objectContaining({ method: "DELETE", path: `${api}/role-bindings/rb-1` })]));
  });

  it("gives no own-binding warning for someone else's binding", async () => {
    hub();
    show("/access/bindings");
    const a = await card("admin on all clusters");
    fireEvent.click(await within(a).findByRole("button", { name: "Remove Alex Morgan's admin" }));
    const d = await screen.findByRole("alertdialog", { name: "Remove Alex Morgan's admin?" });
    expect(d.textContent).not.toContain("your own");
    expect(d.textContent).toContain("no access through groups");
  });

  it("opens the form that gives access with n", async () => {
    hub();
    show("/access/bindings");
    await card("admin on all clusters");
    act(() => {
      document.body.dispatchEvent(new KeyboardEvent("keydown", { key: "n", bubbles: true }));
    });
    expect(await screen.findByRole("form", { name: "Give access" })).toBeTruthy();
  });
});

describe("someone who is not a fleet admin", () => {
  it("sees their own access from /me, asks for no one else's, and gets no button to change it", async () => {
    me = operator;
    hub();
    show("/access/bindings");
    await screen.findByRole("heading", { level: 1, name: "Access" });
    expect(screen.getAllByRole("link").map((l) => l.textContent)).toEqual(["My access", "Tokens"]);
    await screen.findByText("Only an admin of the whole fleet sees and changes who has access.");
    expect(screen.getByRole("region", { name: "operator on all clusters" })).toBeTruthy();
    expect(screen.queryByRole("button")).toBeNull();
    await act(() => new Promise((r) => setTimeout(r, 20)));
    expect(sent.map((s) => s.path).filter((p) => /role-bindings|users|groups/.test(p))).toEqual([]);
  });

  it("is sent from a user's page to their own access", async () => {
    me = operator;
    hub();
    show("/access/users/us-1");
    await screen.findByRole("heading", { level: 1, name: "Access" });
    expect(sent.some((s) => s.path.includes("/users"))).toBe(false);
  });
});

describe("a user's page", () => {
  it("shows the person's groups, their own bindings and what their groups grant", async () => {
    hub();
    show("/access/users/us-1");
    await screen.findByRole("heading", { level: 1, name: "Dana Kim" });
    const access = screen.getByRole("region", { name: "Effective rights" });
    await within(access).findByRole("row", { name: "viewer, own binding" });
    await within(access).findByText("/eng/dev");
    expect(access.textContent).toContain("through");
    expect(screen.getByRole("region", { name: "Groups" }).textContent).toContain("/eng/dev");
  });

  it("shows a disabled user's groups, and nothing granted through them", async () => {
    users = [user("us-1", "Dana Kim", ["/eng/dev"], true)];
    hub();
    show("/access/users/us-1");
    await screen.findByRole("heading", { level: 1, name: "Dana Kim" });
    const access = screen.getByRole("region", { name: "Effective rights" });
    await within(access).findByRole("row", { name: "viewer, own binding" });
    expect(access.textContent).toContain("no access while disabled");
    expect(access.textContent).not.toContain("through");
    expect(screen.getByRole("region", { name: "Groups" }).textContent).toContain("/eng/dev");
    expect(screen.getByRole("button", { name: "Enable" })).toBeTruthy();
  });

  it("shows the bootstrap admin's access and where it comes from, never No access", async () => {
    users = [user("us-1", "Dana Kim", ["minosd-admins"], false, true)];
    bindings = [binding("rb-9", "user", "us-1", "admin", ["cl-a"])];
    hub();
    show("/access/users/us-1");
    await screen.findByRole("heading", { level: 1, name: "Dana Kim" });
    const access = screen.getByRole("region", { name: "Effective rights" });
    const boot = await within(access).findByRole("row", { name: "admin, bootstrap admin" });
    expect(boot.textContent).toContain("all clusters");
    expect(boot.textContent).toContain("bootstrap admin of this hub");
    expect(within(boot).queryByRole("button")).toBeNull();
    const old = within(access).getByRole("row", { name: "admin, own binding" });
    expect(old.textContent).toContain("not in effect");
    expect(within(old).getByRole("button", { name: "Remove the admin binding" })).toBeTruthy();
    expect(access.textContent).not.toContain("No access");
  });

  it("does not offer admin on an own binding of chosen clusters", async () => {
    bindings = [binding("rb-7", "user", "us-1", "operator", ["cl-a"])];
    hub();
    show("/access/users/us-1");
    const line = await screen.findByRole("row", { name: "operator, own binding" });
    const roles = [...within(line).getByLabelText<HTMLSelectElement>("Role").options].map((o) => o.value);
    expect(roles).toEqual(["viewer", "operator"]);
  });

  it("says No access only when nothing grants any", async () => {
    users = [user("us-3", "Sam Lee", ["/eng/qa"])];
    hub();
    show("/access/users/us-3");
    await screen.findByRole("heading", { level: 1, name: "Sam Lee" });
    expect(await within(screen.getByRole("region", { name: "Effective rights" })).findByText(/No access/)).toBeTruthy();
  });

  it("says what the provider must change when the claim gave no groups", async () => {
    users = [{ ...user("us-1", "Dana Kim", []), groupsClaim: "absent" }];
    hub();
    show("/access/users/us-1");
    await screen.findByText("The provider sent no groups claim. Its admin adds it to this client's ID token.");
    expect(screen.getByText("no groups from the provider")).toBeTruthy();
  });

  it("disables with one replace against the version read", async () => {
    hub();
    answer = (s) => json(200, { ...users[0], ...(s.body as object) });
    show("/access/users/us-1");
    fireEvent.click(await screen.findByRole("button", { name: "Disable" }));
    await waitFor(() => expect(writes()).toHaveLength(1));
    const w = writes()[0]!;
    expect([w.method, w.path, w.headers.get("If-Match")]).toEqual(["PUT", `${api}/users/us-1`, '"e-us-1"']);
    expect(w.body).toEqual({ displayName: "Dana Kim", disabled: true });
  });

  it("deletes only after a question that offers to disable instead", async () => {
    hub();
    answer = () => json(204, null);
    show("/access/users/us-1");
    fireEvent.click(await screen.findByRole("button", { name: "Delete…" }));
    const d = await screen.findByRole("alertdialog", { name: "Delete Dana Kim?" });
    expect(within(d).getByRole("button", { name: "Disable instead" })).toBeTruthy();
    expect(writes()).toHaveLength(0);
    fireEvent.click(within(d).getByRole("button", { name: "Delete the user" }));
    await waitFor(() => expect(writes()).toEqual([expect.objectContaining({ method: "DELETE", path: `${api}/users/us-1` })]));
  });
});

describe("what the review asked to hold", () => {
  const addGroup = async (text: string) => {
    const c = await card("operator on alpha");
    fireEvent.click(within(c).getByRole("button", { name: /^\+ group/ }));
    const field = within(c).getByRole("combobox", { name: "Group, as the provider sends it" });
    fireEvent.change(field, { target: { value: text } });
    return { c, field };
  };

  it("Enter sends the typed text when it equals a seen group, and never swaps in another group", async () => {
    hub();
    answer = () => json(201, binding("rb-9", "group", "x", "operator", ["cl-a"]));
    show("/access/bindings");
    const { c, field } = await addGroup("ops");
    await within(c).findByRole("option", { name: /ops-admins/ });
    // The exact name is offered first.
    expect(within(c).getAllByRole("option")[0]!.textContent).toMatch(/^ops\d/);
    fireEvent.keyDown(field, { key: "Enter" });
    fireEvent.submit(field.closest("form")!);
    await waitFor(() => expect(writes()).toHaveLength(1));
    expect((writes()[0]!.body as { subject: { id: string } }).subject.id).toBe("ops");
  });

  it("Enter on a prefix of a seen group sends the prefix as typed", async () => {
    hub();
    answer = () => json(201, binding("rb-9", "group", "x", "operator", ["cl-a"]));
    show("/access/bindings");
    const { c, field } = await addGroup("/eng/q");
    await within(c).findByRole("option", { name: /\/eng\/qa/ });
    fireEvent.keyDown(field, { key: "Enter" });
    expect((field as HTMLInputElement).value).toBe("/eng/q");
    fireEvent.submit(field.closest("form")!);
    await waitFor(() => expect(writes()).toHaveLength(1));
    expect((writes()[0]!.body as { subject: { id: string } }).subject.id).toBe("/eng/q");
  });

  it("a second submit while the first is in flight sends nothing and is not a success", async () => {
    hub();
    let refuse: (r: Response) => void = () => {};
    answer = () => new Promise<Response>((r) => (refuse = r));
    show("/access/bindings");
    const { c, field } = await addGroup("team-a");
    const form = field.closest("form")!;
    fireEvent.submit(form);
    fireEvent.submit(form);
    await waitFor(() => expect(writes()).toHaveLength(1));
    expect(within(c).getByRole("form", { name: "Add a group" })).toBeTruthy();
    refuse(json(422, { title: "Unprocessable", status: 422, detail: "no such cluster" }));
    await within(c).findByText("Not done: no such cluster");
    expect(writes()).toHaveLength(1);
    expect(within(c).getByRole("form", { name: "Add a group" })).toBeTruthy();
  });

  it("after a lost answer, the retry repeats the same key and body; a changed body gets a new key", async () => {
    hub();
    answer = () => {
      throw new TypeError("network down");
    };
    show("/access/bindings");
    const { c, field } = await addGroup("team-b");
    const form = field.closest("form")!;
    fireEvent.submit(form);
    await within(c).findByText(/answer was lost/);
    fireEvent.submit(form);
    await waitFor(() => expect(writes()).toHaveLength(2));
    fireEvent.change(field, { target: { value: "team-c" } });
    fireEvent.submit(form);
    await waitFor(() => expect(writes()).toHaveLength(3));
    const [a, b, d] = writes();
    expect(b!.headers.get("Idempotency-Key")).toBe(a!.headers.get("Idempotency-Key"));
    expect(b!.body).toEqual(a!.body);
    expect(d!.headers.get("Idempotency-Key")).not.toBe(a!.headers.get("Idempotency-Key"));
    expect((d!.body as { subject: { id: string } }).subject.id).toBe("team-c");
  });

  it("under a filter, what stays and the admins of the fleet come from every binding", async () => {
    hub();
    show("/access/bindings?q=role:viewer");
    await card("viewer on all clusters");
    expect(screen.queryByRole("region", { name: "admin on all clusters" })).toBeNull();
    await screen.findByText(/admins of the fleet/);
    expect(document.querySelector(".stl")!.textContent).toContain("2 admins of the fleet");
    fireEvent.click(await screen.findByRole("button", { name: "Remove Dana Kim's viewer" }));
    const d = await screen.findByRole("alertdialog", { name: "Remove Dana Kim's viewer?" });
    expect(d.textContent).toContain("access through /eng/dev");
  });

  it("counts the bootstrap admin among the admins of the fleet, once", async () => {
    users = [user("us-1", "Dana Kim", [], false, true), user("us-2", "Alex Morgan", [])];
    hub();
    show("/access/bindings");
    await screen.findByText(/admins of the fleet/);
    // rb-1 (ops) and rb-2 (Alex) by bindings, Dana by the hub's setting.
    expect(document.querySelector(".stl")!.textContent).toContain("3 admins of the fleet, the bootstrap admin among them");
  });

  it("names the labels in a card's heading, and counts one of a kind in the singular", async () => {
    bindings = [
      binding("rb-1", "group", "ops", "admin"),
      { ...binding("rb-6", "group", "platform", "viewer"), scope: "labels", clusterLabels: { team: "platform" } } as ReturnType<typeof binding>,
      binding("rb-7", "user", "us-1", "viewer"),
    ];
    hub();
    show("/access/bindings");
    const c = await card("viewer on clusters with team=platform");
    expect(c.querySelector("h2")!.textContent).toContain("on clusters with team=platform");
    await screen.findByText(/of the fleet/);
    const line = document.querySelector(".stl")!.textContent;
    expect(line).toContain("2 groups, 1 person");
    expect(line).toContain("1 admin of the fleet");
  });

  it("says the audit log keeps refused changes, and shows an entry's reason in its row", async () => {
    // jsdom has no layout: the list's scroller gets a size, so that its virtual rows are drawn.
    vi.spyOn(HTMLElement.prototype, "clientHeight", "get").mockReturnValue(900);
    hub();
    show("/access/audit");
    expect(await screen.findByText("Changes, sign-ins and refused changes; append-only, no request bodies")).toBeTruthy();
    const row = (await screen.findByText(/pod db\/pg-2 on worker-2/)).closest("tr")!;
    expect(row.textContent).toContain("upgrade-requests ur-1");
    expect(row.textContent).toContain("198.51.100.7");
  });

  it("names a person with their e-mail address in what a grant gives", async () => {
    users = [{ ...user("us-1", "viewer", []), email: "viewer@example.org" } as ReturnType<typeof user>, user("us-2", "Alex Morgan", [])];
    hub();
    show("/access/bindings");
    fireEvent.click(await screen.findByRole("button", { name: /Add access/ }));
    const form = await screen.findByRole("form", { name: "Give access" });
    fireEvent.click(within(form).getByRole("radio", { name: "Person" }));
    fireEvent.change(within(form).getByRole("combobox"), { target: { value: "viewer@" } });
    fireEvent.mouseDown(await within(form).findByRole("option", { name: /viewer/ }));
    await waitFor(() => expect(form.textContent).toContain("Person viewer (viewer@example.org) gets viewer (reading)"));
  });

  it("says the person an exact name finds, with the address, as the list hides the one option equal to the text", async () => {
    users = [{ ...user("us-1", "reader", []), email: "reader@example.org" } as ReturnType<typeof user>, user("us-2", "Alex Morgan", [])];
    hub();
    show("/access/bindings");
    fireEvent.click(await screen.findByRole("button", { name: /Add access/ }));
    const form = await screen.findByRole("form", { name: "Give access" });
    fireEvent.click(within(form).getByRole("radio", { name: "Person" }));
    const box = within(form).getByRole("combobox");
    fireEvent.change(box, { target: { value: "rea" } });
    expect(await within(form).findByRole("option", { name: /reader/ })).toBeTruthy();
    expect(within(form).queryByText(/^Found:/)).toBeNull();
    fireEvent.change(box, { target: { value: "reader" } });
    expect((await within(form).findByText(/^Found:/)).textContent).toBe("Found: reader · reader@example.org");
  });

  it("marks a card of admin on chosen clusters as not in effect, and gives admin on all clusters only", async () => {
    bindings = [...startBindings(), binding("rb-8", "user", "us-1", "admin", ["cl-b"])];
    hub();
    show("/access/bindings");
    const c = await card("admin on beta");
    expect(c.textContent).toContain("not in effect");
    expect(document.querySelector(".stl")!.textContent).toContain("2 admins of the fleet");
    fireEvent.click(screen.getByRole("button", { name: /Add access/ }));
    const form = await screen.findByRole("form", { name: "Give access" });
    fireEvent.click(within(form).getByRole("radio", { name: /admin/ }));
    fireEvent.change(within(form).getByRole("combobox"), { target: { value: "night-shift" } });
    fireEvent.submit(form);
    await waitFor(() => expect(writes()).toHaveLength(1));
    expect(writes()[0]!.body).toMatchObject({ role: "admin", scope: "fleet", clusterIds: [] });
  });

  it("does not add a binding the subject already has, and says so", async () => {
    hub();
    show("/access/bindings");
    await card("admin on all clusters");
    fireEvent.click(screen.getByRole("button", { name: /Add access/ }));
    const form = await screen.findByRole("form", { name: "Give access" });
    fireEvent.click(within(form).getByRole("radio", { name: /admin/ }));
    // The group ops is admin of the fleet already.
    fireEvent.change(within(form).getByRole("combobox"), { target: { value: "ops" } });
    fireEvent.submit(form);
    await within(form).findByText("They have exactly this access already: nothing was added.");
    expect(writes()).toHaveLength(0);
  });

  it("moving one's own fleet admin to a lower role asks first, with the warning", async () => {
    hub();
    answer = (s) => json(200, { ...binding("rb-1", "group", "ops", "viewer"), ...(s.body as object) });
    show("/access/bindings");
    const a = await card("admin on all clusters");
    fireEvent.keyDown(within(a).getByText("ops").closest("li")!, { key: "Enter" });
    const form = within(a).getByRole("form", { name: "Change access" });
    fireEvent.change(within(form).getByLabelText("Role"), { target: { value: "viewer" } });
    fireEvent.click(within(form).getByRole("button", { name: "Save" }));
    const q = await screen.findByRole("alertdialog", { name: "Give up your own admin?" });
    expect(q.textContent).toContain("This is your own admin binding");
    expect(writes()).toHaveLength(0);
    fireEvent.click(within(q).getByRole("button", { name: "Save the change" }));
    await waitFor(() => expect(writes()).toEqual([expect.objectContaining({ method: "PUT", path: `${api}/role-bindings/rb-1` })]));
  });

  it("a user's own line sends a new role only on Save", async () => {
    hub();
    answer = (s) => json(200, { ...binding("rb-4", "user", "us-1", "viewer"), ...(s.body as object) });
    show("/access/users/us-1");
    const line = await screen.findByRole("row", { name: "viewer, own binding" });
    fireEvent.change(within(line).getByLabelText("Role"), { target: { value: "admin" } });
    fireEvent.change(within(line).getByLabelText("Role"), { target: { value: "operator" } });
    await act(() => new Promise((r) => setTimeout(r, 20)));
    expect(writes()).toHaveLength(0);
    fireEvent.click(within(line).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(writes()).toHaveLength(1));
    expect(writes()[0]!.body).toEqual({ role: "operator", scope: "fleet", clusterIds: [] });
  });

  it("a user's own line follows the role another admin gave meanwhile, and offers no Save of the old one", async () => {
    hub();
    show("/access/users/us-1");
    const line = await screen.findByRole("row", { name: "viewer, own binding" });
    expect((within(line).getByLabelText("Role") as HTMLSelectElement).value).toBe("viewer");
    bindings = bindings.map((b) => (b.id === "rb-4" ? { ...b, role: "operator", etag: "e-2" } : b));
    await bindingsChanged();
    const after = await screen.findByRole("row", { name: "operator, own binding" });
    expect((within(after).getByLabelText("Role") as HTMLSelectElement).value).toBe("operator");
    expect(within(after).queryByRole("button", { name: "Save" })).toBeNull();
  });

  it("on one's own page there is no Disable and no Delete, and neither d nor Shift+Delete sends or opens anything", async () => {
    me = { ...admin, userId: "us-1" };
    hub();
    show("/access/users/us-1");
    await screen.findByRole("heading", { level: 1, name: "Dana Kim" });
    expect(screen.queryByRole("button", { name: "Disable" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Delete…" })).toBeNull();
    expect(screen.getByText("You: another admin must disable or delete you.")).toBeTruthy();
    act(() => {
      document.body.dispatchEvent(new KeyboardEvent("keydown", { key: "d", bubbles: true }));
    });
    await act(() => new Promise((r) => setTimeout(r, 20)));
    expect(writes()).toHaveLength(0);
    act(() => {
      document.body.dispatchEvent(new KeyboardEvent("keydown", { key: "Delete", shiftKey: true, bubbles: true }));
    });
    await act(() => new Promise((r) => setTimeout(r, 20)));
    expect(screen.queryByRole("alertdialog")).toBeNull();
    expect(writes()).toHaveLength(0);
  });
});

describe("the second review", () => {
  it("d on someone else's page sends nothing: disabling takes the button", async () => {
    hub();
    show("/access/users/us-1");
    await screen.findByRole("button", { name: "Disable" });
    act(() => {
      document.body.dispatchEvent(new KeyboardEvent("keydown", { key: "d", bubbles: true }));
    });
    await act(() => new Promise((r) => setTimeout(r, 20)));
    expect(writes()).toHaveLength(0);
  });

  it.each(["fail", "capped"] as const)("says what stays through groups is not known when the users read is %s", async (mode) => {
    usersRead = mode;
    hub();
    show("/access/bindings");
    const a = await card("admin on all clusters");
    const remove = await within(a).findByRole("button", { name: /^Remove (us-2|Alex Morgan)'s admin$/ });
    fireEvent.click(remove);
    const d = await screen.findByRole("alertdialog");
    expect(d.textContent).toContain("not known through groups");
    expect(d.textContent).not.toContain("no access through groups");
  });

  it("does not count own bindings it could not read", async () => {
    bindingsRead = "fail";
    hub();
    show("/access/users/us-1");
    await screen.findByRole("heading", { level: 1, name: "Dana Kim" });
    expect(screen.getByRole("region", { name: "Effective rights" }).textContent).toContain("own bindings not known");
    fireEvent.click(screen.getByRole("button", { name: "Delete…" }));
    const d = await screen.findByRole("alertdialog", { name: "Delete Dana Kim?" });
    expect(d.textContent).toContain("how many is not known");
    expect(d.textContent).not.toMatch(/\b0 own bindings/);
  });

  it("a name typed into Give access is not dropped by Esc: only the close button drops it", async () => {
    hub();
    show("/access/bindings");
    fireEvent.click(await screen.findByRole("button", { name: /^Add access/ }));
    const dialog = screen.getByRole("dialog", { name: "Give access" });
    const group = within(dialog).getByRole("combobox", { name: "Group, as the provider sends it" });
    fireEvent.change(group, { target: { value: "platform-operators" } });
    // The first Esc may close the list of names under the field.
    fireEvent.keyDown(group, { key: "Escape" });
    fireEvent.keyDown(group, { key: "Escape" });
    expect((within(dialog).getByRole("combobox", { name: "Group, as the provider sends it" }) as HTMLInputElement).value).toBe("platform-operators");
    expect(within(dialog).getByText("What you typed is not saved: close with ✕ to drop it.")).toBeTruthy();
    fireEvent.click(within(dialog).getByRole("button", { name: "Close" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  });

  it("Give access with nothing typed closes with Esc", async () => {
    hub();
    show("/access/bindings");
    fireEvent.click(await screen.findByRole("button", { name: /^Add access/ }));
    const dialog = screen.getByRole("dialog", { name: "Give access" });
    fireEvent.keyDown(within(dialog).getByRole("radio", { name: "Person" }), { key: "Escape" });
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  });

  it("a change of Person to Group and back keeps nothing of the first", async () => {
    hub();
    show("/access/bindings");
    fireEvent.click(await screen.findByRole("button", { name: /^Add access/ }));
    const form = screen.getByRole("form", { name: "Give access" });
    fireEvent.click(within(form).getByRole("radio", { name: "Person" }));
    const person = within(form).getByRole("combobox", { name: "Person, by name or e-mail" });
    fireEvent.change(person, { target: { value: "Dana" } });
    await within(form).findByRole("option", { name: /Dana Kim/ });
    fireEvent.keyDown(person, { key: "ArrowDown" });
    fireEvent.keyDown(person, { key: "Enter" });
    fireEvent.click(within(form).getByRole("radio", { name: "Group" }));
    fireEvent.change(within(form).getByRole("combobox", { name: "Group, as the provider sends it" }), { target: { value: "ops" } });
    fireEvent.click(within(form).getByRole("radio", { name: "Person" }));
    expect((within(form).getByRole("combobox", { name: "Person, by name or e-mail" }) as HTMLInputElement).value).toBe("");
    fireEvent.click(within(form).getByRole("button", { name: "Give access" }));
    await within(form).findByText("Choose a person.");
    expect(writes()).toHaveLength(0);
  });

  it("a plain Enter sends the form only from the name field", async () => {
    hub();
    show("/access/bindings");
    fireEvent.click(await screen.findByRole("button", { name: /^Add access/ }));
    const form = screen.getByRole("form", { name: "Give access" });
    fireEvent.click(within(form).getByRole("radio", { name: "Chosen clusters" }));
    const find = within(form).getByRole("combobox", { name: "Find a cluster" });
    // fireEvent returns false when the handler prevented the browser's own action.
    expect(fireEvent.keyDown(find, { key: "Enter" })).toBe(false);
    expect(fireEvent.keyDown(within(form).getByRole("radio", { name: "Chosen clusters" }), { key: "Enter" })).toBe(false);
    expect(fireEvent.keyDown(within(form).getByRole("radio", { name: /^admin/ }), { key: "Enter" })).toBe(false);
    expect(fireEvent.keyDown(within(form).getByRole("combobox", { name: "Group, as the provider sends it" }), { key: "Enter" })).toBe(true);
  });

  it("narrowing a binding of one's own group asks first, with the own-binding warning", async () => {
    me = { ...admin, person: { ...admin.person!, groups: ["ops", "/eng/dev"] } };
    hub();
    answer = (s) => json(200, { ...binding("rb-3", "group", "/eng/dev", "viewer", ["cl-a"]), ...(s.body as object) });
    show("/access/bindings");
    const c = await card("operator on alpha");
    fireEvent.keyDown(within(c).getByText("/eng/dev").closest("li")!, { key: "Enter" });
    const form = within(c).getByRole("form", { name: "Change access" });
    fireEvent.change(within(form).getByLabelText("Role"), { target: { value: "viewer" } });
    fireEvent.click(within(form).getByRole("button", { name: "Save" }));
    const q = await screen.findByRole("alertdialog", { name: "Narrow your own access?" });
    expect(q.textContent).toContain("This binding is your own");
    expect(writes()).toHaveLength(0);
    fireEvent.click(within(q).getByRole("button", { name: "Save the change" }));
    await waitFor(() => expect(writes()).toHaveLength(1));
  });
});
