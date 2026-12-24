// A modal dialog of a screen: the browser's own <dialog>, which keeps the
// focus inside while it is open, closes with Esc or a click outside and gives
// the focus back when it closes. It costs no library.

import { useEffect, useId, useRef, useState, type MouseEvent, type ReactNode } from "react";

import { Icon } from "../shell/icons";

/** What closing a dialog with typed text that is not yet sent would lose (keep). */
export const KEEP_TYPED = "Unsaved changes. Close with ✕ to discard them.";

/**
 * The dialog closes only when its owner stops rendering it: onClose is called
 * for what the person did (the close button, Esc, a click on the free part of
 * the window), never for the browser's own "close" event, which anything may
 * fire and which React's development mode fires by running every effect
 * twice. The focus starts on the element marked data-focus, or on the first
 * one. A panel (panel) stands at the right of the window over a clear
 * backdrop, so that the page behind stays in sight; it is modal all the same.
 * A dialog grows with what it holds, and the page scrolls.
 *
 * keep says what closing would lose (typed data, a link nothing has fetched,
 * a value shown once), in a line that ends with how to close anyway. While it
 * is set, Esc and a click outside do nothing but show that line at the foot
 * of the dialog: only the close button at the top right, or the dialog's own
 * buttons, close it.
 */
export function Dialog(p: { title: string; onClose(): void; children: ReactNode; wide?: boolean; panel?: boolean; role?: "dialog" | "alertdialog"; keep?: string }) {
  const ref = useRef<HTMLDialogElement>(null);
  const id = useId();
  const { onClose } = p;
  const keep = p.keep ?? "";
  // Whether the person tried to close it while something would be lost; forgotten once nothing would.
  const [told, setTold] = useState(false);
  if (told && !keep) {
    setTold(false);
  }
  const dismiss = () => {
    if (keep) {
      setTold(true);
    } else {
      onClose();
    }
  };
  // A click is outside when it begins and ends on the backdrop: a selection
  // dragged out of the dialog is not one. The backdrop's clicks reach the
  // dialog element itself, outside its box.
  const downOutside = useRef(false);
  const outside = (e: MouseEvent<HTMLDialogElement>) => {
    if (e.target !== e.currentTarget) {
      return false;
    }
    const r = e.currentTarget.getBoundingClientRect();
    return e.clientX < r.left || e.clientX > r.right || e.clientY < r.top || e.clientY > r.bottom;
  };
  useEffect(() => {
    const d = ref.current;
    if (!d) {
      return;
    }
    if (!d.open) {
      // jsdom has no showModal.
      if (typeof d.showModal === "function") {
        d.showModal();
      } else {
        d.setAttribute("open", "");
      }
    }
    const focus = () => d.querySelector<HTMLElement>("[data-focus]")?.focus();
    focus();
    // Something other than the owner closed the element (a script, or the
    // browser, which closes on a second Esc whatever the page says): it is
    // opened again, with the focus where it started, because the owner still
    // renders it and what it holds was not dismissed by the person.
    const reopen = () => {
      if (d.isConnected && !d.open && typeof d.showModal === "function") {
        d.showModal();
        focus();
      }
    };
    d.addEventListener("close", reopen);
    return () => {
      d.removeEventListener("close", reopen);
      // Leaves the top layer; the "close" event this queues is heard by nobody.
      d.close?.();
    };
  }, []);
  return (
    <dialog
      ref={ref}
      className={`dlg${p.wide ? " wide" : ""}${p.panel ? " pnl" : ""}`}
      aria-labelledby={id}
      role={p.role === "alertdialog" ? "alertdialog" : undefined}
      // Where the browser knows the attribute, Esc asks it for nothing while something would be lost.
      {...(keep ? { closedby: "none" } : {})}
      // Esc is answered here, before the browser takes it as its own request to close; a dialog opened
      // from another one closes alone.
      onKeyDown={(e) => {
        // An Esc something inside took (the editor's search, its extra cursors) is not the dialog's.
        if (e.key === "Escape" && !e.defaultPrevented) {
          e.preventDefault();
          e.stopPropagation();
          dismiss();
        }
      }}
      onCancel={(e) => {
        e.preventDefault();
        dismiss();
      }}
      onPointerDown={(e) => {
        downOutside.current = outside(e);
      }}
      onClick={(e) => {
        if (downOutside.current && outside(e)) {
          dismiss();
        }
        downOutside.current = false;
      }}
    >
      <div className="dh">
        <h2 id={id}>{p.title}</h2>
        <button type="button" className="ibtn" aria-label="Close" onClick={onClose}>
          <Icon name="x" />
        </button>
      </div>
      <div className="db">{p.children}</div>
      <p className="keep" role="status">
        {told && keep ? keep : ""}
      </p>
    </dialog>
  );
}

/** A question before a change in the hub; the button is the only way on. */
export function Confirm(p: { title: string; text?: string; action: string; children?: ReactNode; onCancel(): void; onConfirm(): Promise<void> }) {
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  // State is set on the next render; the lock holds from the first call.
  const inFlight = useRef(false);
  return (
    <Dialog title={p.title} onClose={p.onCancel} role="alertdialog">
      {p.text && <p>{p.text}</p>}
      {p.children}
      <p className="ferr" role="status">
        {error}
      </p>
      <div className="acts">
        <button type="button" className="btn" onClick={p.onCancel}>
          Cancel
        </button>
        <button
          type="button"
          className="btn danger"
          disabled={busy}
          onClick={() => {
            if (inFlight.current) {
              return;
            }
            inFlight.current = true;
            setBusy(true);
            p.onConfirm().catch((e: unknown) => {
              inFlight.current = false;
              setBusy(false);
              setError(`${p.action} failed: ${e instanceof Error ? e.message : "can't connect to minosd"}`);
            });
          }}
        >
          {p.action}
        </button>
      </div>
    </Dialog>
  );
}
