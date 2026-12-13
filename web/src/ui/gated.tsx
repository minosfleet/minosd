// An action the caller's role cannot do: shown greyed where it would be,
// with the reason beside it, as the Upgrades and Apply buttons are. One way
// for every such action: nothing opens that the hub would then refuse.

import { useId, type ReactNode } from "react";

export function Gated({ why, children }: { why: string; children: ReactNode }) {
  const id = useId();
  return (
    <span className="gated">
      <button type="button" className="btn" disabled aria-describedby={id}>
        {children}
      </button>
      <span id={id} className="fhint">
        {why}
      </span>
    </span>
  );
}
