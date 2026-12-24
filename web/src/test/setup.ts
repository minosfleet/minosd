// jsdom has no layout: what the virtual list and the theme read from the
// browser is stood in for here.
import { cleanup } from "@testing-library/react";
import { afterEach, vi } from "vitest";

import { brokenAnswers, held } from "./contract";

class NoResizeObserver {
  observe() {}
  unobserve() {}
  disconnect() {}
}
globalThis.ResizeObserver ??= NoResizeObserver as unknown as typeof ResizeObserver;

window.matchMedia ??= ((query: string) => ({
  matches: false,
  media: query,
  onchange: null,
  addListener() {},
  removeListener() {},
  addEventListener() {},
  removeEventListener() {},
  dispatchEvent: () => false,
})) as unknown as typeof window.matchMedia;

Element.prototype.scrollTo ??= function scrollTo() {};
Element.prototype.scrollIntoView ??= function scrollIntoView() {};

// Every stub of fetch answers as the contract says (contract.ts). The hooks
// after a test run last to first, so this one, which may throw, stands before
// the cleanup.
const stubGlobal = vi.stubGlobal.bind(vi);
vi.stubGlobal = (name, value) => stubGlobal(name, name === "fetch" && typeof value === "function" ? held(value as typeof fetch) : value);
afterEach(() => {
  const broken = brokenAnswers();
  if (broken.length > 0) {
    throw new Error(`answers minosd never gives:\n  ${broken.join("\n  ")}`);
  }
});

afterEach(() => cleanup());

// CodeMirror measures text through ranges, which jsdom does not lay out.
const noRects = () => Object.assign([], { item: () => null }) as unknown as DOMRectList;
Range.prototype.getClientRects ??= noRects;
Range.prototype.getBoundingClientRect ??= () => new DOMRect();
