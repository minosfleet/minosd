// The five states of who is signed in, against a stand-in for GET /me.

import { QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter, Route, Routes } from "react-router";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { newQueryClient } from "../api/client";
import { getGetMeQueryKey, getListClustersQueryOptions } from "../api/gen/minosd";
import { Gate, SignedOutPage, SIGNING_OUT } from "./session";

const person = {
  kind: "user",
  userId: "us-1",
  person: { issuer: "urn:example:idp", subject: "s-1", email: "alex@example.org", groups: ["platform"] },
  grants: [
    { role: "admin", scope: "fleet", clusterIds: [] },
    { role: "operator", scope: "clusters", clusterIds: ["cl-a", "cl-b"] },
  ],
  expiresAt: "2026-11-24T18:40:00Z",
};

function answer(status: number, body: unknown): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": status >= 400 ? "application/problem+json" : "application/json" },
  });
}

/** GET /me answers with each of `answers` in turn, the last one again after that; every other read with `other`. */
function me(...answers: (() => Response)[]) {
  return meAnd(() => answer(200, { items: [] }), ...answers);
}

function meAnd(other: () => Response, ...answers: (() => Response)[]) {
  const calls: string[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (url: string | URL | Request) => {
      const path = new URL(String(url), location.origin).pathname;
      calls.push(path);
      if (path !== "/api/v1alpha1/me") {
        return other();
      }
      const next = (answers.length > 1 ? answers.shift() : answers[0])!;
      return next();
    }),
  );
  return calls;
}

/** A screen that reads the list of clusters. */
function Reads() {
  const q = useQuery(getListClustersQueryOptions());
  return <h1>{q.isError ? "a screen, read failed" : "a screen"}</h1>;
}

function show(path: string, client: QueryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })) {
  const view = render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[path]}>
        <Routes>
          <Route path="/signed-out" element={<SignedOutPage />} />
          <Route element={<Gate />}>
            <Route path="/reads" element={<Reads />} />
            <Route
              path="*"
              element={
                <>
                  <h1>a screen</h1>
                  {/* An input the page does not control: its value lives only while the screen is the same element. */}
                  <input aria-label="draft" />
                </>
              }
            />
          </Route>
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
  return { ...view, client };
}

beforeEach(() => sessionStorage.clear());
afterEach(() => vi.unstubAllGlobals());

describe("who is signed in", () => {
  it("1. without a session shows the sign-in, which comes back to the address asked for", async () => {
    me(() => answer(401, { title: "Unauthorized", status: 401 }));
    show("/clusters/cl-a?sort=name#health");
    const go = await screen.findByRole("link", { name: "Continue to sign-in" });
    expect(go.getAttribute("href")).toBe("/auth/login?return_to=%2Fclusters%2Fcl-a%3Fsort%3Dname%23health");
    expect(screen.getByText("/clusters/cl-a?sort=name#health")).toBeTruthy();
    expect(screen.queryByText("a screen")).toBeNull();
  });

  it("2. with roles shows the screen, and who is signed in in the top bar", async () => {
    me(() => answer(200, person));
    const { container } = show("/clusters");
    await screen.findByText("a screen");
    const status = container.querySelector("header.top")!;
    expect(status.textContent).toContain("alex@example.org");
    expect(status.textContent).toContain("admin on all clusters, operator on 2 clusters");
    expect(status.textContent).toContain("until");
    const form = status.querySelector("form")!;
    expect(form.getAttribute("method")).toBe("post");
    expect(form.getAttribute("action")).toBe("/auth/logout");
    // No field: the body the browser sends is empty.
    expect(form.querySelectorAll("[name]").length).toBe(0);
    expect(new FormData(form).entries().next().done).toBe(true);
  });

  it("2. shortens a long list of roles, with the rest on Access", async () => {
    const many = { ...person, grants: [...person.grants, { role: "viewer", scope: "clusters", clusterIds: ["cl-c"] }, { role: "viewer", scope: "clusters", clusterIds: ["cl-d"] }] };
    me(() => answer(200, many));
    show("/");
    // In the menu of who is signed in, closed until it is opened.
    const rest = await screen.findByRole("link", { name: "and 2 more", hidden: true });
    expect(rest.getAttribute("href")).toBe("/access");
  });

  it("3. with no role says to ask an admin, and offers sign-out only", async () => {
    me(() => answer(200, { ...person, grants: [] }));
    show("/");
    await screen.findByRole("heading", { name: "Signed in, no access" });
    expect(screen.getByText(/map one of your groups to a role/)).toBeTruthy();
    expect(screen.getByText("platform")).toBeTruthy();
    expect(screen.getByRole("button", { name: "Sign out" }).closest("form")?.getAttribute("action")).toBe("/auth/logout");
    expect(screen.queryByText("a screen")).toBeNull();
  });

  it("4. a 503 is never sent to sign-in: it says what the hub said and offers to try again", async () => {
    const calls = me(
      () => answer(503, { title: "Service Unavailable", status: 503, detail: "the identity provider cannot be reached; try again shortly" }),
      () => answer(200, person),
    );
    show("/clusters");
    await screen.findByRole("heading", { name: "The hub is not answering" });
    expect(screen.getByText("503, service unavailable")).toBeTruthy();
    expect(screen.queryByRole("link", { name: /sign-in/i })).toBeNull();
    expect(document.querySelector('a[href^="/auth/login"]')).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Try again" }));
    await screen.findByText("a screen");
    expect(calls.filter((c) => c === "/api/v1alpha1/me").length).toBe(2);
  });

  it("4. no answer at all is not sent to sign-in either", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn(async () => {
        throw new TypeError("Failed to fetch");
      }),
    );
    show("/");
    await screen.findByText("none, the hub cannot be reached");
    expect(document.querySelector('a[href^="/auth/login"]')).toBeNull();
  });

  it("5. after a sign-out that stayed on the hub, says the provider may still have the person signed in", async () => {
    me(() => answer(401, { title: "Unauthorized", status: 401 }));
    show("/signed-out");
    await screen.findByRole("heading", { name: "Signed out" });
    expect(screen.getByText(/identity provider may still have you signed in/)).toBeTruthy();
    expect(screen.getByRole("link", { name: "Sign in again" }).getAttribute("href")).toBe("/auth/login?return_to=%2F");
  });

  it("5. the signed-out page never says the session ended when the hub answers 503", async () => {
    const calls = me(
      () => answer(503, { title: "Service Unavailable", status: 503, detail: "the store is not answering" }),
      () => answer(200, person),
    );
    show("/signed-out");
    await screen.findByRole("heading", { name: "The hub is not answering" });
    expect(screen.queryByText(/session on this hub has ended/)).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Try again" }));
    await screen.findByText("a screen");
    expect(calls.filter((c) => c === "/api/v1alpha1/me").length).toBe(2);
  });

  it("5. the signed-out page never says the session ended when the hub cannot be reached", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn(async () => {
        throw new TypeError("Failed to fetch");
      }),
    );
    show("/signed-out");
    await screen.findByText("none, the hub cannot be reached");
    expect(screen.queryByText(/session on this hub has ended/)).toBeNull();
  });

  it("5. a sign-out reported ended but unrecorded says signed out also when the hub then answers 503", async () => {
    sessionStorage.setItem(SIGNING_OUT, "1");
    me(() => answer(503, { title: "Service Unavailable", status: 503 }));
    show("/signed-out?sign-out=not-recorded");
    await screen.findByRole("heading", { name: "Signed out" });
    expect(screen.getByText(/could not record the sign-out/)).toBeTruthy();
  });

  it("5. a link from elsewhere to an unrecorded sign-out, during an outage, does not say the session ended", async () => {
    me(() => answer(503, { title: "Service Unavailable", status: 503 }));
    show("/signed-out?sign-out=not-recorded");
    await screen.findByRole("heading", { name: "The hub is not answering" });
    expect(screen.queryByText(/session on this hub has ended/)).toBeNull();
  });

  it("5. the signed-out page opened while signed in goes to the console", async () => {
    me(() => answer(200, person));
    show("/signed-out");
    await screen.findByText("a screen");
    expect(screen.queryByText("Signed out")).toBeNull();
  });

  it("a sign-out the hub could not finish says so while the session works, and offers it again", async () => {
    sessionStorage.setItem(SIGNING_OUT, "1");
    me(() => answer(200, person));
    show("/signed-out?sign-out=not-ended");
    await screen.findByRole("heading", { name: "Sign-out did not finish" });
    expect(screen.getByText(/still signed in/)).toBeTruthy();
    const again = screen.getByRole("button", { name: "Sign out" }).closest("form")!;
    expect(again.getAttribute("method")).toBe("post");
    expect(again.getAttribute("action")).toBe("/auth/logout");
    expect(screen.getByRole("link", { name: "Back to minosd" }).getAttribute("href")).toBe("/");
    expect(screen.queryByText("a screen")).toBeNull();
    await waitFor(() => expect(sessionStorage.getItem(SIGNING_OUT)).toBeNull());
  });

  it("a sign-out the hub could not finish is shown also when the hub cannot say who is signed in", async () => {
    sessionStorage.setItem(SIGNING_OUT, "1");
    me(() => answer(503, { title: "Service Unavailable", status: 503, detail: "the store is not answering" }));
    show("/signed-out?sign-out=not-ended");
    await screen.findByRole("heading", { name: "Sign-out did not finish" });
    expect(screen.getByRole("button", { name: "Sign out" }).closest("form")!.getAttribute("action")).toBe("/auth/logout");
  });

  it("a link from elsewhere to an unfinished sign-out, with no sign-out sent in this tab, goes to the console", async () => {
    me(() => answer(200, person));
    show("/signed-out?sign-out=not-ended");
    await screen.findByText("a screen");
    expect(screen.queryByText("Sign-out did not finish")).toBeNull();
  });

  it("a link from elsewhere to an unrecorded sign-out, with no sign-out sent in this tab, says nothing of a record", async () => {
    me(() => answer(401, { title: "Unauthorized", status: 401 }));
    show("/signed-out?sign-out=not-recorded");
    await screen.findByRole("heading", { name: "Signed out" });
    expect(screen.queryByText(/could not record/)).toBeNull();
  });

  it("a sign-out reported unfinished whose session has ended after all says signed out", async () => {
    sessionStorage.setItem(SIGNING_OUT, "1");
    me(() => answer(401, { title: "Unauthorized", status: 401 }));
    show("/signed-out?sign-out=not-ended");
    await screen.findByRole("heading", { name: "Signed out" });
    expect(screen.queryByText("Sign-out did not finish")).toBeNull();
  });

  it("a sign-out the hub could not record says signed out, and that it was not recorded", async () => {
    sessionStorage.setItem(SIGNING_OUT, "1");
    me(() => answer(401, { title: "Unauthorized", status: 401 }));
    show("/signed-out?sign-out=not-recorded");
    await screen.findByRole("heading", { name: "Signed out" });
    expect(screen.getByText(/could not record the sign-out/)).toBeTruthy();
    expect(screen.getByText(/identity provider may still have you signed in/)).toBeTruthy();
  });

  it("the plain signed-out page says nothing of a record", async () => {
    sessionStorage.setItem(SIGNING_OUT, "1");
    me(() => answer(401, { title: "Unauthorized", status: 401 }));
    show("/signed-out?sign-out=anything");
    await screen.findByRole("heading", { name: "Signed out" });
    expect(screen.queryByText(/could not record/)).toBeNull();
  });

  it("a sign-out that failed and was left does not make a later 401 say signed out", async () => {
    sessionStorage.setItem(SIGNING_OUT, "1");
    me(
      () => answer(200, person),
      () => answer(401, { title: "Unauthorized", status: 401 }),
    );
    const { client } = show("/clusters");
    await screen.findByText("a screen");
    await client.invalidateQueries({ queryKey: getGetMeQueryKey() });
    await screen.findByText("Your session has ended.");
    expect(screen.queryByText("Signed out")).toBeNull();
  });

  it("GET /me answering 401 when asked again keeps the screen, says the session ended and offers the sign-in in a new tab", async () => {
    me(
      () => answer(200, person),
      () => answer(401, { title: "Unauthorized", status: 401 }),
    );
    const { client } = show("/clusters");
    await screen.findByText("a screen");
    fireEvent.change(screen.getByRole("textbox", { name: "draft" }), { target: { value: "typed before the session ended" } });
    await client.invalidateQueries({ queryKey: getGetMeQueryKey() });
    expect(client.getQueryData(getGetMeQueryKey())).toBeTruthy();
    const go = await screen.findByRole("link", { name: "sign in again in a new tab" });
    expect([go.getAttribute("href"), go.getAttribute("target")]).toEqual(["/auth/login?return_to=%2F", "_blank"]);
    // What is on the screen, a draft included, is not thrown away: the screen is the same one, not drawn anew.
    expect(screen.getByText("a screen")).toBeTruthy();
    expect((screen.getByRole("textbox", { name: "draft" }) as HTMLInputElement).value).toBe("typed before the session ended");
    expect(screen.queryByRole("link", { name: "Continue to sign-in" })).toBeNull();
  });

  it("a 401 of another read makes the console ask GET /me again, and says the session ended on the screen it keeps", async () => {
    const calls = meAnd(
      () => answer(401, { title: "Unauthorized", status: 401 }),
      () => answer(200, person),
      () => answer(401, { title: "Unauthorized", status: 401 }),
    );
    show("/reads", newQueryClient());
    await screen.findByText("Your session has ended.");
    expect(screen.queryByRole("link", { name: "Continue to sign-in" })).toBeNull();
    // Asked again at least once: the query client and the gate may each ask.
    expect(calls.filter((c) => c === "/api/v1alpha1/me").length).toBeGreaterThanOrEqual(2);
  });

  it("5. back from the provider's sign-out, says signed out without that sentence, once", async () => {
    sessionStorage.setItem(SIGNING_OUT, "1");
    me(() => answer(401, { title: "Unauthorized", status: 401 }));
    const first = show("/");
    await screen.findByRole("heading", { name: "Signed out" });
    expect(screen.queryByText(/may still have you signed in/)).toBeNull();
    await waitFor(() => expect(sessionStorage.getItem(SIGNING_OUT)).toBeNull());
    first.unmount();
    show("/");
    await screen.findByRole("link", { name: "Continue to sign-in" });
  });

  it("sending the sign-out form leaves the mark for the page after it", async () => {
    me(() => answer(200, person));
    const { container } = show("/");
    await screen.findByText("a screen");
    const form = container.querySelector("header form") as HTMLFormElement;
    form.addEventListener("submit", (e) => e.preventDefault());
    fireEvent.submit(form);
    expect(sessionStorage.getItem(SIGNING_OUT)).toBe("1");
  });
});
