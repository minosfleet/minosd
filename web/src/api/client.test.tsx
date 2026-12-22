// A read that failed is not started again by every part of the screen that
// reads it too: a screen that waits for a read before it draws, and then
// draws a part with the same read in it, would otherwise never end asking.

import { QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";

import { newQueryClient } from "./client";
import { getGetClusterHealthQueryOptions } from "./gen/minosd";

const health = getGetClusterHealthQueryOptions("cl-a");

/** A hub that answers every read with this status; the count of the reads of the health. */
function hub(status: number) {
  const reads = { n: 0 };
  vi.stubGlobal(
    "fetch",
    vi.fn(async (url: string | URL | Request) => {
      if (new URL(String(url), location.origin).pathname.endsWith("/health") && ++reads.n > 50) {
        // Gives in, so that a loop ends the test and does not hang it.
        return new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } });
      }
      return new Response(JSON.stringify({ title: "Refused", status }), { status, headers: { "Content-Type": "application/problem+json" } });
    }),
  );
  return reads;
}

function Part() {
  return <p>{useQuery(health).isError ? "not read" : "read"}</p>;
}

/** Draws nothing until its read has answered or failed, then a part that reads the same. */
function Screen() {
  return useQuery(health).isPending ? null : <Part />;
}

const show = (client = newQueryClient()) =>
  render(
    <QueryClientProvider client={client}>
      <Screen />
    </QueryClientProvider>,
  );

const after = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));

describe("a read the hub refuses", () => {
  afterEach(() => {
    vi.useRealTimers();
    vi.unstubAllGlobals();
  });

  // 500 is tried three times in all, a refusal once.
  it.each([
    [401, 1],
    [403, 1],
    [500, 3],
  ])("with %i is asked %i time(s), though a part of the screen reads it again", async (status, times) => {
    vi.useFakeTimers();
    const reads = hub(status);
    show();
    await after(20_000);
    expect(reads.n).toBe(times);
    expect(screen.getByText("not read")).toBeTruthy();
  });

  it("is asked again by a screen opened later", async () => {
    vi.useFakeTimers();
    const reads = hub(403);
    const client = newQueryClient();
    const first = show(client);
    await after(1000);
    first.unmount();
    await after(10_000);
    show(client);
    await after(1000);
    expect(reads.n).toBe(2);
  });
});
