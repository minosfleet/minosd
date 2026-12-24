import { renderHook, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";

import { MAX_TEXT, useValidation } from "./validate";

afterEach(() => vi.unstubAllGlobals());

describe("useValidation", () => {
  it("sends no text longer than the hub takes, and says why", async () => {
    const fetch = vi.fn();
    vi.stubGlobal("fetch", fetch);
    const { result } = renderHook(() => useValidation("cl-a", "a".repeat(MAX_TEXT + 1), undefined, 0));
    await waitFor(() => expect(result.current.v.state).toBe("failed"));
    expect(result.current.v).toEqual({ state: "failed", text: "longer than 262,144 characters" });
    expect(fetch).not.toHaveBeenCalled();
  });
});
