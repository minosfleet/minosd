// The YAML editor as the screens that edit a text take it: loaded on its
// own, so that a screen draws and reads its data while the editor is on its
// way. Its place is held at its size until then (nothing moves), marked
// data-loading for the timing check: the screen is not usable before it.
// Whoever opens such a screen starts the load at once (loadPatchText).

import { lazy, Suspense, type ComponentProps } from "react";

import type { PatchText as Text } from "./patchText";

export type { EditorHandle } from "./editor";

/** Starts loading the editor; the browser fetches it once. */
export const loadPatchText = () => import("./patchText");

const Lazy = lazy(() => loadPatchText().then((m) => ({ default: m.PatchText })));

export function PatchText(p: ComponentProps<typeof Text>) {
  const rows = p.rows ?? 22;
  return (
    <Suspense
      fallback={
        <div className="cmw" data-loading="">
          <div style={{ height: `${rows * 20 + 18}px` }} className="cmh" />
          <p className="dim cmr" />
        </div>
      }
    >
      <Lazy {...p} />
    </Suspense>
  );
}
