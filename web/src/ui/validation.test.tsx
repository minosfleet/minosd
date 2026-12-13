import { render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";

import type { Checked } from "../lib/layers";
import { Problems } from "./validation";

const result = (over: Partial<Checked>): Checked => ({
  problems: [],
  errors: 0,
  warnings: 0,
  validated: ["1.13"],
  notValidated: [],
  applyWarnings: [],
  neverApplied: 0,
  ...over,
});

describe("the editor's line", () => {
  it("gives the reason of the path it names, and only of that one", () => {
    render(
      <Problems
        v={{
          state: "done",
          result: result({
            neverApplied: 2,
            firstNeverApplied: { document: "v1alpha1", path: "machine.env.A", notApplied: true, notAppliedFor: "needsReboot", warnings: [] },
          }),
        }}
        onLine={() => {}}
      />,
    );
    const line = screen.getByRole("status").textContent ?? "";
    expect(line).toContain("never changes v1alpha1 · machine.env.A: Talos 1.13 takes it only with a reboot");
    expect(line).toContain("It never changes 1 other path either, each for its own reason.");
    expect(line).not.toContain("authorities");
  });
});
