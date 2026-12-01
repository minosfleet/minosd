import { act, fireEvent, render, screen } from "@testing-library/react";
import { useState } from "react";
import { describe, expect, it } from "vitest";

import { Value } from "./bits";
import { Dialog } from "./Dialog";
import { ShownOnce } from "./ShownOnce";

const hex = "ab12cd34".repeat(8);

describe("Value", () => {
  it("shows a clear value, and a digest only as a mark", () => {
    const { container } = render(
      <>
        <Value v={{ kind: "clear", text: "ghcr.io/siderolabs/installer:v1.14.5" }} />
        <Value v={{ kind: "digest", digest: { algorithm: "hmac-sha256", hex } }} />
      </>,
    );
    expect(container.textContent).toContain("ghcr.io/siderolabs/installer:v1.14.5");
    expect(container.textContent).toContain("differs");
    // Not the digest, not a part of it, not in a tooltip.
    expect(container.innerHTML).not.toContain(hex.slice(0, 6));
  });
});

function Owner() {
  const [secret, setSecret] = useState<string | null>("minosd_token_s3cr3t");
  return (
    <>
      <output data-testid="held">{secret === null ? "none" : "held"}</output>
      {secret !== null && <ShownOnce title="Token" what="token" revoke="revoke it" secret={secret} onClose={() => setSecret(null)} />}
    </>
  );
}

describe("ShownOnce", () => {
  it("shows the secret once, and forgets it when it closes", () => {
    const { container } = render(<Owner />);
    expect(screen.getByLabelText("The token").textContent).toBe("minosd_token_s3cr3t");
    act(() => void fireEvent.click(screen.getByRole("button", { name: "I have copied it" })));
    expect(screen.getByTestId("held").textContent).toBe("none");
    expect(container.innerHTML).not.toContain("s3cr3t");
    expect(document.body.innerHTML).not.toContain("s3cr3t");
  });
});

/** A dialog whose owner says whether closing it would lose something. */
function Held({ keep }: { keep: string }) {
  const [open, setOpen] = useState(true);
  return open ? (
    <Dialog title="A panel" panel keep={keep} onClose={() => setOpen(false)}>
      <p>Inside</p>
    </Dialog>
  ) : (
    <p>closed</p>
  );
}

// jsdom gives every box the size 0 at 0,0: a click at 5,5 on the dialog element itself is on its backdrop.
const clickOutside = (d: HTMLElement) => {
  fireEvent.pointerDown(d, { clientX: 5, clientY: 5 });
  fireEvent.click(d, { clientX: 5, clientY: 5 });
};

describe("Dialog", () => {
  it("closes on a click outside when nothing would be lost, and not on a click inside", () => {
    render(<Held keep="" />);
    const d = screen.getByRole("dialog");
    fireEvent.pointerDown(screen.getByText("Inside"), { clientX: 5, clientY: 5 });
    fireEvent.click(screen.getByText("Inside"), { clientX: 5, clientY: 5 });
    expect(screen.queryByText("closed")).toBeNull();
    // A press inside dragged out to the backdrop is not a click outside.
    fireEvent.pointerDown(screen.getByText("Inside"));
    fireEvent.click(d, { clientX: 5, clientY: 5 });
    expect(screen.queryByText("closed")).toBeNull();
    clickOutside(d);
    screen.getByText("closed");
  });

  it("stays on a click outside or Esc when something would be lost, says why at its foot, and closes by its close button", () => {
    render(<Held keep="The link is unused: close with ✕ to end it." />);
    const d = screen.getByRole("dialog");
    expect(d.getAttribute("closedby")).toBe("none");
    const line = d.querySelector("p.keep");
    expect(line?.textContent).toBe("");
    clickOutside(d);
    fireEvent.keyDown(d, { key: "Escape" });
    expect(screen.queryByText("closed")).toBeNull();
    expect(line?.textContent).toBe("The link is unused: close with ✕ to end it.");
    expect(line?.getAttribute("role")).toBe("status");
    fireEvent.click(screen.getByRole("button", { name: "Close" }));
    screen.getByText("closed");
  });

  it("closes alone on Esc when opened from another dialog", () => {
    function Nested() {
      const [outer, setOuter] = useState(true);
      const [inner, setInner] = useState(true);
      return outer ? (
        <Dialog title="Outer" panel onClose={() => setOuter(false)}>
          <p>{inner ? "inner open" : "inner closed"}</p>
          {inner && (
            <Dialog title="Inner" onClose={() => setInner(false)}>
              <p>Inner text</p>
            </Dialog>
          )}
        </Dialog>
      ) : (
        <p>outer closed</p>
      );
    }
    render(<Nested />);
    fireEvent.keyDown(screen.getByText("Inner text"), { key: "Escape" });
    screen.getByText("inner closed");
    expect(screen.queryByText("outer closed")).toBeNull();
  });
});
