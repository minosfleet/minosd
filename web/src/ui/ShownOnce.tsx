// A secret the hub issues (a join token, a hub token) is in the one response
// that creates it, and in no read afterwards: the hub keeps only a hash. The
// interface shows it once, here, and keeps it nowhere else:
//
//   - the create is called directly, never through the query or mutation
//     cache, so no cache holds the response (the lint refuses the mutation
//     hooks of these creates, and a test walks the caches);
//   - the value lives in the state of the dialog's owner, which drops it when
//     the dialog closes, and when the page is left for another document;
//   - it is never put in the address, in browser storage or in a log.
//
// The dialog is drawn in the document's body, outside whatever region of the
// page its owner sits in, so that no live region announces the value. Esc
// and a click outside do not close it: the value cannot be shown again, so it
// goes away only by a button.

import { useEffect, useId, useState, type ReactNode } from "react";
import { createPortal } from "react-dom";

import { Icon } from "../shell/icons";
import { Rows } from "./bits";
import { Dialog } from "./Dialog";

/** `rows` are the facts of this secret (how long it is valid, where it goes), between when it is shown and what to do if it was not copied. */
export function ShownOnce(p: { title: string; secret: string; what: string; revoke: string; rows?: [string, ReactNode][]; children?: ReactNode; onClose(): void }) {
  const [copied, setCopied] = useState<"" | "yes" | "no">("");
  const label = useId();
  const { onClose } = p;
  // A page kept by the browser for Back and Forward would come back with the
  // value still shown: it is dropped when the page is left.
  useEffect(() => {
    window.addEventListener("pagehide", onClose);
    return () => window.removeEventListener("pagehide", onClose);
  }, [onClose]);
  const copy = async () => {
    try {
      await navigator.clipboard.writeText(p.secret);
      setCopied("yes");
    } catch {
      setCopied("no");
    }
  };
  return createPortal(
    <Dialog title={p.title} onClose={onClose} wide role="alertdialog" keep="The value is shown only now: close with ✕ or I have copied it.">
      <div className="secret">
        <span id={label} className="vh">
          The {p.what}
        </span>
        <code data-secret role="textbox" aria-readonly="true" aria-labelledby={label} tabIndex={0}>
          {p.secret}
        </code>
        <button type="button" className="btn" data-focus onClick={() => void copy()}>
          <Icon name={copied === "yes" ? "check" : "copy"} />
          {copied === "yes" ? "Copied" : "Copy"}
        </button>
      </div>
      <p className="ferr" role="status">
        {copied === "no" ? "The browser did not allow copying: select the value and copy it by hand." : ""}
      </p>
      <Rows
        label={`About the ${p.what}`}
        rows={[
          ["Shown", "only now; closing forgets it, and the hub keeps a hash"],
          ...(p.rows ?? []),
          ["Not copied?", p.revoke],
          ["Clipboard", "keeps it; the interface does not clear it"],
        ]}
      />
      {p.children}
      <div className="acts">
        <button type="button" className="btn primary" onClick={onClose}>
          I have copied it
        </button>
      </div>
    </Dialog>,
    document.body,
  );
}
