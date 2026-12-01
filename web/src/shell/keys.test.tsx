// A key pressed as soon as a screen is in the page reaches its handler: the
// handlers are attached in the commit that draws the screen, not after the
// paint. The key is sent from a MutationObserver, which runs right after the
// commit and before React's passive effects.

import { useState, type ReactElement } from "react";
import { createRoot } from "react-dom/client";
import { afterEach, beforeEach, expect, it } from "vitest";

import { useGlobalKeys, useScreenKey } from "./keys";

const flag = globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean };
let actWas: boolean | undefined;
beforeEach(() => {
  // React is driven as the browser drives it, without act(), which would run every effect at once.
  actWas = flag.IS_REACT_ACT_ENVIRONMENT;
  flag.IS_REACT_ACT_ENVIRONMENT = false;
});
afterEach(() => {
  flag.IS_REACT_ACT_ENVIRONMENT = actWas;
});

/** Renders el into a new root and sends key the moment `h1` is in the page; resolves after the next task. */
async function pressWhenDrawn(el: ReactElement, key: KeyboardEventInit) {
  const host = document.createElement("div");
  document.body.append(host);
  const sent = new Promise<void>((resolve) => {
    const mo = new MutationObserver(() => {
      if (host.querySelector("h1")) {
        mo.disconnect();
        document.body.dispatchEvent(new KeyboardEvent("keydown", { ...key, bubbles: true, cancelable: true }));
        resolve();
      }
    });
    mo.observe(host, { childList: true, subtree: true });
  });
  const root = createRoot(host);
  root.render(el);
  await sent;
  await new Promise((r) => setTimeout(r, 50));
  return () => {
    root.unmount();
    host.remove();
  };
}

it("a screen's key pressed as soon as the screen is drawn reaches it", async () => {
  const got: string[] = [];
  function Screen() {
    useScreenKey("e", () => got.push("e"));
    return <h1>drawn</h1>;
  }
  const done = await pressWhenDrawn(<Screen />, { key: "e" });
  expect(got).toEqual(["e"]);
  done();
});

it("Ctrl K pressed as soon as the console is drawn opens the palette", async () => {
  function Console() {
    const [open, setOpen] = useState(false);
    useGlobalKeys({ navigate() {}, openPalette: () => setOpen(true), openKeys() {}, list: () => null, blocked: false });
    return (
      <>
        <h1>drawn</h1>
        {open && <p role="dialog">palette</p>}
      </>
    );
  }
  const done = await pressWhenDrawn(<Console />, { key: "k", ctrlKey: true });
  expect(document.querySelector("[role=dialog]")?.textContent).toBe("palette");
  done();
});
