// jsdom has no layout: what the virtual list and the theme read from the
// browser is stood in for here.
import { cleanup } from "@testing-library/react";
import { afterAll, afterEach, vi } from "vitest";

import { brokenAnswers, held, lateAnswers, settled } from "./contract";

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

// Every stub of fetch answers as the contract says (contract.ts), and there
// is one way to make one: a spy on the global would go round the check. The
// hooks after a test run last to first, so this one, which may throw, stands
// before the cleanup.
const stubGlobal = vi.stubGlobal.bind(vi);
vi.stubGlobal = (name, value) => stubGlobal(name, name === "fetch" && typeof value === "function" ? held(value as typeof fetch) : value);
const spyOn = vi.spyOn.bind(vi) as (...a: unknown[]) => unknown;
vi.spyOn = ((on: unknown, name: unknown, ...rest: unknown[]) => {
  if (on === globalThis && name === "fetch") {
    throw new Error('stub fetch with vi.stubGlobal("fetch", …): its answers are held to the contract');
  }
  return spyOn(on, name, ...rest);
}) as typeof vi.spyOn;
const none = (broken: string[]) => {
  if (broken.length > 0) {
    throw new Error(`answers minosd never gives:\n  ${broken.join("\n  ")}`);
  }
};
afterEach(async () => {
  await settled();
  none(brokenAnswers());
});
afterAll(async () => none(await lateAnswers()));

afterEach(() => cleanup());

// CodeMirror measures text through ranges, which jsdom does not lay out.
const noRects = () => Object.assign([], { item: () => null }) as unknown as DOMRectList;
Range.prototype.getClientRects ??= noRects;
Range.prototype.getBoundingClientRect ??= () => new DOMRect();
