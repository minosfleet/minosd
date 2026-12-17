// A draft that is not saved asks before the screen is left: a key or the
// palette of the console, a link, or closing the page. Used by the screens
// that hold typed text in the page (the configuration's editor, a patch's
// inline editor).

import { useEffect, useState } from "react";
import { useNavigate } from "react-router";

import { useLeaveGuard } from "../shell/keys";
import { Confirm } from "./Dialog";

/**
 * While dirty, holds the address the person tried to go to until they
 * answer. ask(path) says whether it held one; the element is the question.
 */
export function useDraftGuard(dirty: boolean, text = "Your changes are not saved."): { ask(path: string): boolean; question: React.ReactNode } {
  const navigate = useNavigate();
  const [leaving, setLeaving] = useState<string | null>(null);
  const ask = (path: string) => {
    if (dirty) {
      setLeaving(path);
    }
    return dirty;
  };
  useLeaveGuard(dirty ? ask : null);
  useEffect(() => {
    if (!dirty) {
      return;
    }
    const onClick = (e: MouseEvent) => {
      const a = e.target instanceof Element ? e.target.closest("a[href]") : null;
      if (!(a instanceof HTMLAnchorElement) || e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey || a.target) {
        return;
      }
      const to = new URL(a.href, location.href);
      if (to.origin !== location.origin || to.pathname === location.pathname) {
        return;
      }
      e.preventDefault();
      e.stopPropagation();
      setLeaving(to.pathname + to.search);
    };
    const onUnload = (e: BeforeUnloadEvent) => e.preventDefault();
    document.addEventListener("click", onClick, true);
    window.addEventListener("beforeunload", onUnload);
    return () => {
      document.removeEventListener("click", onClick, true);
      window.removeEventListener("beforeunload", onUnload);
    };
  }, [dirty]);
  const question = leaving ? (
    <Confirm
      title="Leave without saving?"
      text={text}
      action="Leave without saving"
      onCancel={() => setLeaving(null)}
      onConfirm={async () => {
        const to = leaving;
        setLeaving(null);
        navigate(to);
      }}
    />
  ) : null;
  return { ask, question };
}
