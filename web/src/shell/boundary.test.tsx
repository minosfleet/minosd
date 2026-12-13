// A screen whose code cannot be loaded says so, with a way to load it
// again, and another address draws its own screen.

import { render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";

import { ScreenBoundary } from "./boundary";

function Broken(): never {
  throw new Error("Failed to fetch dynamically imported module");
}

afterEach(() => {
  vi.restoreAllMocks();
});

describe("a screen that cannot be drawn", () => {
  it("says so with a way to load it again, and another address starts afresh", () => {
    vi.spyOn(console, "error").mockImplementation(() => {});
    const { rerender } = render(
      <ScreenBoundary at="/clusters/cl-a">
        <Broken />
      </ScreenBoundary>,
    );
    expect(screen.getByRole("alert").textContent).toContain("This screen could not be loaded");
    expect(screen.getByRole("button", { name: "Load it again" })).toBeTruthy();

    rerender(
      <ScreenBoundary at="/clusters/cl-a">
        <p>the same address</p>
      </ScreenBoundary>,
    );
    expect(screen.queryByText("the same address")).toBeNull();

    rerender(
      <ScreenBoundary at="/clusters">
        <p>another screen</p>
      </ScreenBoundary>,
    );
    expect(screen.getByText("another screen")).toBeTruthy();
    expect(screen.queryByRole("alert")).toBeNull();
  });
});
