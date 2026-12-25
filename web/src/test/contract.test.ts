// The check that holds every answer of a test to the contract can itself go
// red: each way an answer may be none of the hub's.
import { afterEach, describe, expect, it, vi } from "vitest";

import { json, someCluster } from "./answers";
import { anotherHub, broken, brokenAnswers, held, lateAnswers, settled } from "./contract";

const JSON_TYPE = "application/json";
const cluster = { id: "cl-1", name: "one", labels: {}, etag: "1", createdAt: "2026-01-01T00:00:00Z", leadBy: "hub", attachment: { state: "pending", mode: "observe" } };
const said = (body: object | string, { method = "GET", path = "/api/v1alpha1/clusters/cl-1", status = 200, type = JSON_TYPE } = {}) =>
  broken(method, path, status, type, typeof body === "string" ? body : JSON.stringify(body));

describe("an answer held to the contract", () => {
  it("is taken when the hub may give it", () => {
    expect(said(cluster)).toEqual([]);
    expect(said(cluster, { type: "application/json; charset=utf-8" })).toEqual([]);
    expect(said({ items: [cluster] }, { path: "/api/v1alpha1/clusters" })).toEqual([]);
    expect(said({ title: "Not found", status: 404 }, { status: 404, type: "application/problem+json" })).toEqual([]);
    expect(said("", { method: "DELETE", status: 204, type: "" })).toEqual([]);
  });

  it.each<[string, string[], RegExp]>([
    ["a path that is no operation", said(cluster, { path: "/api/v1alpha1/klusters/cl-1" }), /no operation of the contract/],
    ["a method the path does not have", said(cluster, { method: "PUT", path: "/api/v1alpha1/clusters" }), /no operation of the contract/],
    ["a status the operation does not answer with", said(cluster, { status: 202 }), /has no answer 202/],
    ["a field that is missing", said({ ...cluster, leadBy: undefined }), /'leadBy'/],
    ["a field nobody declared", said({ ...cluster, colour: "red" }), /\/colour: /],
    ["a field of another type", said({ ...cluster, name: 7 }), /\/name: must be string/],
    ["a word that is none of the list", said({ ...cluster, leadBy: "nobody" }), /\/leadBy: must be equal to one of the allowed values/],
    ["the same, deeper", said({ items: [{ ...cluster, attachment: { state: "gone", mode: "observe" } }] }, { path: "/api/v1alpha1/clusters" }), /\/items\/0\/attachment\/state/],
    ["a time that is none", said({ ...cluster, createdAt: "yesterday" }), /\/createdAt: must match format/],
    ["a stream where there is none", said("", { type: "text/event-stream" }), /not text\/event-stream/],
    ["another content type", said(cluster, { type: "text/plain" }), /not text\/plain/],
    ["an error that is no problem details", said({ title: "x", status: 404 }, { status: 404 }), /not application\/json/],
    ["a body that is no JSON", said("<html>"), /is no JSON/],
    ["a body where there is none", said(cluster, { method: "DELETE", status: 204 }), /204 has no body/],
  ])("is not, with %s", (_, got, want) => {
    expect(got.join("\n")).toMatch(want);
  });
});

describe("a stub of fetch", () => {
  // What these tests break on purpose is read here, before setup.ts does.
  afterEach(() => void brokenAnswers());

  it("tells what its answers broke, once, and answers as it did", async () => {
    const stub = vi.fn(async (url: RequestInfo | URL) => (String(url).endsWith("cl-1") ? json(200, someCluster({ id: "cl-1", name: "one" })) : json(200, { odd: true })));
    vi.stubGlobal("fetch", stub);
    expect(await (await fetch("/api/v1alpha1/clusters/cl-1")).json()).toMatchObject({ id: "cl-1" });
    expect(brokenAnswers()).toEqual([]);
    expect(await (await fetch("/api/v1alpha1/clusters/cl-2")).json()).toEqual({ odd: true });
    await fetch(new Request(`${location.origin}/api/v1alpha1/clusters/cl-2`, { method: "PATCH" }));
    const got = brokenAnswers();
    expect(got.some((s) => s.startsWith("GET /api/v1alpha1/clusters/cl-2: 200"))).toBe(true);
    expect(got.some((s) => s.startsWith("PATCH /api/v1alpha1/clusters/cl-2: no operation"))).toBe(true);
    expect(brokenAnswers()).toEqual([]);
    expect(stub).toHaveBeenCalledTimes(3);
  });

  it("is not held for a file of the console itself, nor for a stream", async () => {
    const answers = held(vi.fn<typeof fetch>(async (url) => new Response("x", { headers: { "Content-Type": String(url).includes("events") ? "text/event-stream" : "text/html" } })));
    await answers("/index.html");
    await answers("/api/v1alpha1/events");
    expect(brokenAnswers()).toEqual([]);
  });

  it("may answer as another hub would, in what it says only, and must then", async () => {
    const answers = held(vi.fn<typeof fetch>(async (url) => json(200, String(url).endsWith("cl-1") ? { ...cluster, leadBy: "nobody" } : { odd: true })));
    anotherHub("a later release", /leadBy/);
    await answers("/api/v1alpha1/clusters/cl-1");
    expect(brokenAnswers()).toEqual([]);
    anotherHub("a later release", /leadBy/);
    expect(brokenAnswers()).toEqual(["anotherHub (a later release): no answer breaks /leadBy/"]);
    anotherHub("a later release", /leadBy/);
    await answers("/api/v1alpha1/clusters/cl-1");
    await answers("/api/v1alpha1/clusters/cl-2");
    const others = brokenAnswers();
    expect(others.length).toBeGreaterThan(0);
    expect(others.every((s) => s.startsWith("GET /api/v1alpha1/clusters/cl-2"))).toBe(true);
    await answers("/api/v1alpha1/clusters/cl-1");
    expect(brokenAnswers(), "the leave is for one test").toHaveLength(1);
  });

  it("is waited for a little, and told as late when it comes after its test", async () => {
    let come = () => {};
    const answers = held(vi.fn<typeof fetch>((url) => new Promise((done) => {
      const answer = () => done(json(200, { odd: true }));
      if (String(url).endsWith("cl-1")) {
        queueMicrotask(answer);
      } else {
        come = answer;
      }
    })));
    void answers("/api/v1alpha1/clusters/cl-1");
    const last = answers("/api/v1alpha1/clusters/cl-2");
    await settled();
    const soon = brokenAnswers();
    expect(soon.length).toBeGreaterThan(0);
    expect(soon.every((s) => s.startsWith("GET /api/v1alpha1/clusters/cl-1"))).toBe(true);
    setTimeout(come, 30);
    const late = await lateAnswers();
    await last;
    expect(brokenAnswers(), "none of the next test's").toEqual([]);
    expect(late.length).toBeGreaterThan(0);
    expect(late.every((s) => s.startsWith("GET /api/v1alpha1/clusters/cl-2"))).toBe(true);
    expect(await lateAnswers()).toEqual([]);
  });

  it("is no Response, and is told so", async () => {
    await held(vi.fn(async () => ({ ok: true })) as unknown as typeof fetch)("/api/v1alpha1/clusters/cl-1");
    expect(brokenAnswers()).toEqual(["GET /api/v1alpha1/clusters/cl-1: the stub gave no Response"]);
  });

  it("is made one way: a spy on the global would go round the check", () => {
    expect(() => vi.spyOn(globalThis, "fetch")).toThrow(/vi\.stubGlobal/);
  });
});
