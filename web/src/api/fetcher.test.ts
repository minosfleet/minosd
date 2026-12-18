import { describe, expect, it, vi } from "vitest";

import { UNREACHABLE } from "../lib/stream";
import { ApiError, apiFetch, describedClusterType, isDescribedCluster } from "./fetcher";
import { getListClustersUrl } from "./gen/minosd";

describe("apiFetch", () => {
  it("sends the request to the same origin with the session cookie", async () => {
    const fetch = vi.spyOn(globalThis, "fetch").mockResolvedValue(new Response('{"items":[]}', { status: 200 }));
    await expect(apiFetch("/api/v1alpha1/clusters")).resolves.toEqual({ items: [] });
    const init = fetch.mock.calls[0]?.[1];
    expect(init?.credentials).toBe("same-origin");
    expect(new Headers(init?.headers).get("Accept")).toContain("application/problem+json");
  });

  it("tells the live stream when a read got no answer, not when it was aborted", async () => {
    const told = vi.fn();
    window.addEventListener(UNREACHABLE, told);
    vi.spyOn(globalThis, "fetch").mockRejectedValueOnce(new TypeError("Failed to fetch"));
    await expect(apiFetch("/api/v1alpha1/clusters")).rejects.toBeInstanceOf(TypeError);
    expect(told).toHaveBeenCalledTimes(1);
    vi.spyOn(globalThis, "fetch").mockRejectedValueOnce(new DOMException("aborted", "AbortError"));
    await expect(apiFetch("/api/v1alpha1/clusters")).rejects.toBeInstanceOf(DOMException);
    expect(told).toHaveBeenCalledTimes(1);
    window.removeEventListener(UNREACHABLE, told);
  });

  it("turns problem details into an error that carries them", async () => {
    vi.spyOn(globalThis, "fetch").mockResolvedValue(
      new Response('{"title":"Bad Request","status":400,"detail":"query parameter sort: not one of the values"}', { status: 400 }),
    );
    const err = await apiFetch("/api/v1alpha1/clusters").catch((e: unknown) => e);
    expect(err).toBeInstanceOf(ApiError);
    expect((err as ApiError).status).toBe(400);
    expect((err as ApiError).message).toBe("query parameter sort: not one of the values");
  });

  it("repeats a filter for each value, as the contract says", () => {
    expect(getListClustersUrl({ health: ["degraded", "unhealthy"], sort: "-name", pageSize: 100 })).toBe(
      "/api/v1alpha1/clusters?health=degraded&health=unhealthy&sort=-name&pageSize=100",
    );
  });
});

describe("isDescribedCluster", () => {
  it("tells the described cluster's 409 by its problem type, not by words", () => {
    expect(isDescribedCluster(new ApiError(409, { type: describedClusterType, detail: "any words" }))).toBe(true);
    expect(isDescribedCluster(new ApiError(409, { detail: "the cluster has a description" }))).toBe(false);
    expect(isDescribedCluster(new ApiError(412, { type: describedClusterType }))).toBe(false);
    expect(isDescribedCluster(new Error("x"))).toBe(false);
  });
});
