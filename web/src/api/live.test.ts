// The live stream marks what an event can change as stale, except the reads
// of an object being deleted: read again after the delete, they would answer
// 404 while the panel that showed the object is still going.

import { QueryClient } from "@tanstack/react-query";
import { act, renderHook } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { streamLostAt, UNREACHABLE } from "../lib/stream";
import { holdReads, isHeld, releaseReads, useLiveUpdates } from "./live";

class FakeSource {
  static last: FakeSource | null = null;
  static readonly CLOSED = 2;
  readyState = 1;
  onopen: (() => void) | null = null;
  onerror: (() => void) | null = null;
  private handlers = new Map<string, ((e: MessageEvent<string>) => void)[]>();
  constructor() {
    FakeSource.last = this;
  }
  addEventListener(type: string, fn: (e: MessageEvent<string>) => void) {
    this.handlers.set(type, [...(this.handlers.get(type) ?? []), fn]);
  }
  /** id: the event's id, which the browser sends back when it opens the stream again. */
  emit(type: string, data: string, id = "") {
    for (const fn of this.handlers.get(type) ?? []) {
      fn(new MessageEvent(type, { data, lastEventId: id }));
    }
  }
  close() {}
}

const gone = "/api/v1alpha1/clusters/cl-gone";
const keys = {
  gone: [gone],
  goneMachines: [`${gone}/machines`, { role: ["controlplane"] }],
  other: ["/api/v1alpha1/clusters/cl-other"],
  list: ["/api/v1alpha1/clusters", { pageSize: 50 }],
};

function stale(client: QueryClient): Record<keyof typeof keys, boolean> {
  const out = {} as Record<keyof typeof keys, boolean>;
  for (const [name, key] of Object.entries(keys) as [
    keyof typeof keys,
    unknown[],
  ][]) {
    out[name] = client.getQueryState(key)?.isInvalidated ?? false;
  }
  return out;
}

describe("the live stream and a delete in flight", () => {
  let client: QueryClient;
  beforeEach(() => {
    vi.useFakeTimers();
    vi.stubGlobal("EventSource", FakeSource);
    client = new QueryClient();
    for (const key of Object.values(keys)) {
      client.setQueryData(key, {});
    }
  });
  afterEach(() => {
    releaseReads(gone);
    vi.useRealTimers();
    vi.unstubAllGlobals();
  });

  for (const [what, send] of [
    [
      "an event",
      () =>
        FakeSource.last?.emit(
          "resource",
          JSON.stringify({ kind: "cluster", id: "cl-other", type: "updated" }),
        ),
    ],
    ["a reset", () => FakeSource.last?.emit("reset", "")],
  ] as const) {
    it(`does not read again the object being deleted, or anything under it, on ${what}`, () => {
      renderHook(() => useLiveUpdates(client));
      holdReads(gone);
      act(() => {
        send();
        vi.advanceTimersByTime(1000);
      });
      expect(stale(client)).toEqual({
        gone: false,
        goneMachines: false,
        other: true,
        list: true,
      });
    });
  }

  it("reads the fleet's lists of requests again when one of them changed: the top bar shows what runs", () => {
    renderHook(() => useLiveUpdates(client));
    for (const [kind, list] of [["applyRequest", "apply-requests"], ["upgradeRequest", "upgrade-requests"]] as const) {
      const key = [`/api/v1alpha1/${list}`, { pageSize: 20 }];
      client.setQueryData(key, {});
      act(() => {
        FakeSource.last?.emit("resource", JSON.stringify({ kind, id: "x-1", type: "updated" }));
        vi.advanceTimersByTime(1000);
      });
      expect(client.getQueryState(key)?.isInvalidated, kind).toBe(true);
    }
  });

  it("reads it again once the delete failed and the hold is let go", () => {
    renderHook(() => useLiveUpdates(client));
    holdReads(gone);
    releaseReads(gone);
    act(() => {
      FakeSource.last?.emit(
        "resource",
        JSON.stringify({ kind: "cluster", id: "cl-gone", type: "updated" }),
      );
      vi.advanceTimersByTime(1000);
    });
    expect(stale(client)).toEqual({
      gone: true,
      goneMachines: true,
      other: true,
      list: true,
    });
  });

  it("holds a path and what is under it, not a path that only starts the same", () => {
    holdReads(gone);
    expect(isHeld([gone])).toBe(true);
    expect(isHeld([`${gone}/intent/paths`])).toBe(true);
    expect(isHeld([`${gone}0`])).toBe(false);
    expect(isHeld(["/api/v1alpha1/clusters"])).toBe(false);
  });
});

describe("a stream the browser closed", () => {
  let client: QueryClient;
  beforeEach(() => {
    vi.useFakeTimers();
    vi.stubGlobal("EventSource", FakeSource);
    client = new QueryClient();
    client.setQueryData(keys.other, {});
  });
  afterEach(() => {
    vi.useRealTimers();
    vi.unstubAllGlobals();
  });

  it("is offline, then opened again after a pause, and what it missed is read again", () => {
    const { result } = renderHook(() => useLiveUpdates(client));
    const first = FakeSource.last;
    act(() => first?.onopen?.());
    expect(result.current).toBe("live");

    act(() => {
      if (first) {
        first.readyState = FakeSource.CLOSED;
      }
      first?.onerror?.();
    });
    expect(result.current).toBe("offline");
    expect(FakeSource.last).toBe(first);

    act(() => void vi.advanceTimersByTime(2000));
    const second = FakeSource.last;
    expect(second).not.toBe(first);
    expect(client.getQueryState(keys.other)?.isInvalidated).toBe(false);

    act(() => second?.onopen?.());
    expect(result.current).toBe("live");
    act(() => void vi.advanceTimersByTime(1000));
    expect(client.getQueryState(keys.other)?.isInvalidated).toBe(true);
  });

  // The browser opens a broken stream again by itself, and the hub then sends what came after the
  // last event's id. A stream that had carried no event has no id: it starts from now.
  const reopened = () => {
    const s = FakeSource.last!;
    act(() => {
      s.readyState = 0;
      s.onerror?.();
    });
    act(() => {
      s.readyState = 1;
      s.onopen?.();
      vi.advanceTimersByTime(1000);
    });
    return client.getQueryState(keys.other)?.isInvalidated;
  };

  it("reads everything again when the browser itself opened again a stream that had carried no event", () => {
    renderHook(() => useLiveUpdates(client));
    act(() => FakeSource.last?.onopen?.());
    expect(reopened()).toBe(true);
  });

  it("reads nothing again when the hub goes on from the last event the stream carried", () => {
    renderHook(() => useLiveUpdates(client));
    act(() => FakeSource.last?.onopen?.());
    act(() => {
      FakeSource.last?.emit("resource", JSON.stringify({ kind: "user", id: "us-1", type: "updated" }), "41");
      vi.advanceTimersByTime(1000);
    });
    expect(reopened()).toBe(false);
  });

  it("waits twice as long each time it fails again, up to a minute", () => {
    renderHook(() => useLiveUpdates(client));
    const fail = () =>
      act(() => {
        const s = FakeSource.last;
        if (s) {
          s.readyState = FakeSource.CLOSED;
        }
        s?.onerror?.();
      });
    const waits = [2000, 4000, 8000, 16000, 32000, 60000, 60000];
    for (const w of waits) {
      fail();
      const before = FakeSource.last;
      act(() => void vi.advanceTimersByTime(w - 1));
      expect(FakeSource.last).toBe(before);
      act(() => void vi.advanceTimersByTime(1));
      expect(FakeSource.last).not.toBe(before);
    }
  });
});

describe("the live stream lost", () => {
  beforeEach(() => {
    vi.useFakeTimers();
    vi.stubGlobal("EventSource", FakeSource);
  });
  afterEach(() => {
    vi.useRealTimers();
    vi.unstubAllGlobals();
  });

  it("is marked from the first error after it was open, kept through the retries, and cleared when it opens again", () => {
    const client = new QueryClient();
    const hook = renderHook(() => useLiveUpdates(client));
    const first = FakeSource.last!;
    // An error before the stream was ever open is the start, not a loss.
    act(() => first.onerror?.());
    expect(streamLostAt()).toBeUndefined();
    act(() => first.onopen?.());
    act(() => first.onerror?.());
    const at = streamLostAt();
    expect(at).toBeTypeOf("number");
    first.readyState = FakeSource.CLOSED;
    act(() => first.onerror?.());
    expect(streamLostAt()).toBe(at);
    act(() => vi.advanceTimersByTime(3000));
    act(() => FakeSource.last?.onopen?.());
    expect(streamLostAt()).toBeUndefined();
    act(() => FakeSource.last?.onerror?.());
    hook.unmount();
    expect(streamLostAt()).toBeUndefined();
  });
});

// The review: the browser went offline with the stream open, the stream
// never failed, and the console said "live" and green for ten minutes.
describe("the network gone under an open stream", () => {
  beforeEach(() => {
    vi.useFakeTimers();
    vi.stubGlobal("EventSource", FakeSource);
  });
  afterEach(() => {
    vi.useRealTimers();
    vi.unstubAllGlobals();
  });

  for (const [what, event] of [
    ["the browser going offline", "offline"],
    ["a read that got no answer", UNREACHABLE],
  ] as const) {
    it(`is lost at once on ${what}, and live again only when a new stream opens`, () => {
      const client = new QueryClient();
      const hook = renderHook(() => useLiveUpdates(client));
      const first = FakeSource.last!;
      act(() => first.onopen?.());
      expect(hook.result.current).toBe("live");
      act(() => void window.dispatchEvent(new Event(event)));
      expect(hook.result.current).toBe("offline");
      expect(streamLostAt()).toBeTypeOf("number");
      // The closed stream's late words change nothing.
      act(() => first.onopen?.());
      expect(hook.result.current).toBe("offline");
      act(() => void window.dispatchEvent(new Event("online")));
      const second = FakeSource.last!;
      expect(second).not.toBe(first);
      expect(hook.result.current).toBe("offline");
      act(() => second.onopen?.());
      expect(hook.result.current).toBe("live");
      expect(streamLostAt()).toBeUndefined();
      hook.unmount();
    });
  }
});
